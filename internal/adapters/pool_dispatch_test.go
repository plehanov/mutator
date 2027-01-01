//go:build linux

package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

func TestPoolDispatchJournalsLostReplyBeforeFencedMove(t *testing.T) {
	key := strings.Repeat("a", 64)
	d := poolDispatch{
		path:     filepath.Join(t.TempDir(), "journal.json"),
		machines: map[string]poolAccess{"local": {ID: "local"}, "peer": {ID: "peer"}},
		tasks: map[string]domain.PoolTask{
			"first": {ID: "first", Profile: "fixture", Cores: 1, MemoryMiB: 32},
			"child": {ID: "child", Profile: "fixture", Cores: 1, MemoryMiB: 32, DependsOn: []string{"first"}},
		},
		plan: domain.PoolPlanningResult{Assignments: []domain.PoolAssignment{{Task: "first", Machine: "local"}, {Task: "child", Machine: "local"}}},
		input: domain.PoolPlanningInput{SnapshotKey: key, ToolchainKey: key, Machines: []domain.PoolNode{
			{ID: "peer", Online: true, SnapshotKey: key, ToolchainKey: key, Cores: 2, MemoryMiB: 128, MaxParallel: 2},
		}},
	}
	if err := d.loadJournal(); err != nil {
		t.Fatal(err)
	}
	updates := []string{}
	reachable := false
	d.send = func(_ context.Context, m poolAccess, _ string, raw, out any) error {
		req := raw.(poolWorkerRequest)
		updates = append(updates, m.ID+":"+req.Task.ID+":"+req.Action)
		result := out.(*poolWorkerStatus)
		if m.ID == "local" && req.Task.ID == "first" {
			if req.Action == "start" {
				var saved poolJournal
				if err := decodeFile(d.path, &saved); err != nil || saved.Tasks["first"][0].State != "sending" {
					t.Fatal("sent before durable attempt", err, saved)
				}
			}
			if !reachable {
				return errors.New("connection lost")
			}
			result.State = "fenced"
		} else if m.ID == "peer" {
			result.State = "succeeded"
		} else {
			result.State = "submitted"
		}
		return nil
	}
	ctx := context.Background()
	if err := d.step(ctx, false); err != nil {
		t.Fatal(err)
	}
	first := d.journal.Tasks["first"][0]
	if first.State != "unconfirmed" || !slices.Equal(updates, []string{"local:first:start"}) {
		t.Fatal(first, updates)
	}
	// A later invocation must retain identity; status never submits an uncertain attempt.
	d.journal = poolJournal{}
	if err := d.loadJournal(); err != nil {
		t.Fatal(err)
	}
	if err := d.step(ctx, false); err != nil {
		t.Fatal(err)
	}
	if err := d.move(ctx, "first", "peer"); err == nil || len(d.journal.Tasks["first"]) != 1 {
		t.Fatal("moved an unreachable attempt", err, d.journal)
	}
	reachable = true
	if err := d.move(ctx, "first", "peer"); err != nil {
		t.Fatal(err)
	}
	if err := d.step(ctx, false); err != nil {
		t.Fatal(err)
	}
	want := []string{"local:first:start", "local:first:status", "local:first:fence", "local:first:fence", "peer:first:start", "local:child:start"}
	attempts := d.journal.Tasks["first"]
	if !slices.Equal(updates, want) || attempts[0].State != "fenced" || attempts[1].Batch == first.Batch {
		t.Fatal(updates, attempts)
	}
}

func TestPoolWorkerFencePreventsStartAndRespectsAdmission(t *testing.T) {
	root := t.TempDir()
	c := Config{StateDir: root}
	req := poolWorkerRequest{Version: 1, Action: "fence", Batch: "pool-test", Task: domain.PoolTask{ID: "work"},
		Probe: infrastructure.PoolProbeRequest{Source: root, Workspace: root}}
	r, err := handlePoolWorker(c, req, "pool-test.work")
	if err != nil || r.State != "fenced" {
		t.Fatal(r, err)
	}
	req.Action = "start"
	r, err = handlePoolWorker(c, req, "pool-test.work")
	if err != nil || r.State != "fenced" {
		t.Fatal(r, err)
	}
	if _, err := os.Stat(filepath.Join(root, "batches", "pool-test.json")); !os.IsNotExist(err) {
		t.Fatal("fenced task reached spool", err)
	}
	req.Batch = "pool-accepted"
	binding := filepath.Join(root, "pool", "attempts", req.Batch)
	marker := req
	marker.Action = ""
	if err := publishSame(filepath.Join(binding, "request.json"), marker); err != nil {
		t.Fatal(err)
	}
	if err := publishSame(filepath.Join(binding, "admission.json"), BatchManifest{Version: 1, ID: req.Batch}); err != nil {
		t.Fatal(err)
	}
	req.Action = "fence"
	r, err = handlePoolWorker(c, req, "pool-accepted.work")
	if err != nil || r.State != "submitted" {
		t.Fatal(r, err)
	}
}

func TestPoolDispatchBindsTaskSnapshotAndProbeToAssignedStand(t *testing.T) {
	common, taskKey, toolchain := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	task := domain.PoolTask{ID: "suite", Profile: "unit", Inputs: []string{"private-suite"}, Platforms: []string{"linux/amd64"}}
	d := poolDispatch{
		config: poolAccessConfig{Include: []string{"common"}, ToolchainID: "fixture", Tools: []string{"shell"}},
		input: domain.PoolPlanningInput{SnapshotKey: common, ToolchainKey: toolchain, RunnerVersion: "fixture",
			TaskSnapshots: map[string]string{"suite": taskKey},
			Machines: []domain.PoolNode{{ID: "amd", Online: true, SnapshotKey: common, ToolchainKey: toolchain,
				RunnerVersion: "fixture", Platform: "linux/amd64", TaskSnapshots: map[string]string{"suite": taskKey}}},
		},
		machines: map[string]poolAccess{"amd": {ID: "amd", Source: "/fixture", Workspace: "/fixture", Mutator: "/mutator"}},
	}
	d.send = func(_ context.Context, _ poolAccess, _ string, raw, out any) error {
		req := raw.(poolWorkerRequest)
		if req.SnapshotKey != taskKey || req.ToolchainKey != toolchain ||
			!slices.Equal(req.Probe.TaskInputs["suite"], task.Inputs) ||
			!slices.Equal(req.Probe.Include, []string{"common"}) {
			t.Fatal("wrong task verification contract:", req)
		}
		out.(*poolWorkerStatus).State = "submitted"
		return nil
	}
	if _, err := d.contact(context.Background(), task, poolAttempt{Machine: "amd", Batch: "fixture"}, "start"); err != nil {
		t.Fatal(err)
	}
}

func TestPoolWorkerRejectsTaskInputChangeAfterInventory(t *testing.T) {
	root := t.TempDir()
	source, workspace := filepath.Join(root, "source"), filepath.Join(root, "workspace")
	for _, path := range []string{source, filepath.Join(workspace, "configs")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, content := range map[string]string{"common": "same", "suite": "original"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := json.Marshal(map[string]any{"version": 1, "memory_mib": 4096,
		"system_reserve_mib": 64, "cgroup_parent": "/sys/fs/cgroup/fixture",
		"tools": map[string]any{"executables": map[string]string{"shell": "/bin/sh"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "configs", "host.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	task := domain.PoolTask{ID: "suite", Profile: "unit", Inputs: []string{"suite"}}
	probe := infrastructure.PoolProbeRequest{Version: 1, Source: source, Workspace: workspace,
		Include: []string{"common"}, ToolchainID: "fixture", Tools: []string{"shell"},
		TaskInputs: map[string][]string{"suite": task.Inputs}}
	node, err := infrastructure.ProbePoolNode(probe, version)
	if err != nil {
		t.Fatal(err)
	}
	request := poolWorkerRequest{Version: 1, Action: "start", Batch: "pool-stale", Task: task,
		Probe: probe, SnapshotKey: node.TaskSnapshots["suite"], ToolchainKey: node.ToolchainKey}
	if err := os.WriteFile(filepath.Join(source, "suite"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	status, err := handlePoolWorker(Config{StateDir: filepath.Join(root, "state")}, request, "pool-stale.suite")
	if err != nil || status.State != "not_submitted" || status.Reason == "" {
		t.Fatal(status, err)
	}
	if _, err := os.Stat(filepath.Join(root, "state", "batches", request.Batch+".json")); !os.IsNotExist(err) {
		t.Fatal("stale task was admitted", err)
	}
}
