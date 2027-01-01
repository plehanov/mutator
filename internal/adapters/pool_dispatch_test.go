//go:build linux

package adapters

import (
	"context"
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
