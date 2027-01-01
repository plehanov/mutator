//go:build linux

package infrastructure

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestPoolProbeChecksTaskInputsOnlyOnEligiblePlatform(t *testing.T) {
	root := t.TempDir()
	source, workspace := filepath.Join(root, "source"), filepath.Join(root, "workspace")
	if err := os.MkdirAll(filepath.Join(workspace, "configs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, value string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(source, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("common", "same")
	write("local-only", "original")
	config := map[string]any{
		"version": 1, "memory_mib": 4096, "system_reserve_mib": 64,
		"cgroup_parent": "/sys/fs/cgroup/fixture", "tools": map[string]any{
			"executables": map[string]string{"shell": "/bin/sh"},
		},
	}
	b, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "configs", "host.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	req := PoolProbeRequest{Version: 1, Source: source, Workspace: workspace, Include: []string{"common"},
		ToolchainID: "fixture", Tools: []string{"shell"}, TaskInputs: map[string][]string{"one": {"local-only"}},
		TaskPlatforms: map[string][]string{"one": {"linux/" + runtime.GOARCH}}}
	node, err := ProbePoolNode(req, "fixture")
	if err != nil || len(node.TaskSnapshots["one"]) != 64 {
		t.Fatal(node, err)
	}
	initial := node.TaskSnapshots["one"]
	write("local-only", "changed")
	node, err = ProbePoolNode(req, "fixture")
	if err != nil || node.TaskSnapshots["one"] == initial || node.SnapshotKey == "" {
		t.Fatal(node, err)
	}
	if err := os.Remove(filepath.Join(source, "local-only")); err != nil {
		t.Fatal(err)
	}
	node, err = ProbePoolNode(req, "fixture")
	if err != nil || node.TaskSnapshots["one"] != "" || node.TaskErrors["one"] == "" || !node.Online {
		t.Fatal(node, err)
	}
	req.TaskPlatforms["one"] = []string{"linux/other"}
	node, err = ProbePoolNode(req, "fixture")
	if err != nil || node.TaskSnapshots["one"] != "" || node.TaskErrors["one"] != "" || !node.Online {
		t.Fatal(node, err)
	}
}
