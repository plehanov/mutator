//go:build linux

package adapters

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

func TestPoolSSHProbeUsesAliasAndSendsDataOnStdin(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$@" > "$ARGS_FILE"
cat > "$REQUEST_FILE"
printf '{"online":true,"cores":4,"memory_mib":1024,"max_parallel":2}\n'
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	argsPath, reqPath := filepath.Join(dir, "args"), filepath.Join(dir, "request")
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("ARGS_FILE", argsPath)
	t.Setenv("REQUEST_FILE", reqPath)
	m := poolAccess{ID: "server", SSH: "stand-alias", Source: "/srv/with a space", Workspace: "/srv/checks", Mutator: "/opt/owner's dir/mutator"}
	c := poolAccessConfig{Include: []string{"src"}, ToolchainID: "compiler-v1", Tools: []string{"go"}}
	n, err := probeStand(context.Background(), c, m, nil)
	if err != nil || n.ID != "server" || !n.Online {
		t.Fatal(n, err)
	}
	args, err := os.ReadFile(argsPath)
	if err != nil || !strings.Contains(string(args), "StrictHostKeyChecking=yes\n") ||
		!strings.Contains(string(args), "stand-alias\nexec '/opt/owner'\\''s dir/mutator' pool __inspect\n") ||
		strings.Contains(string(args), m.Source) {
		t.Fatalf("%s (%v)", args, err)
	}
	req, err := os.ReadFile(reqPath)
	if err != nil {
		t.Fatal(err)
	}
	var payload infrastructure.PoolProbeRequest
	if err := json.Unmarshal(req, &payload); err != nil || payload.Source != m.Source || payload.Workspace != m.Workspace {
		t.Fatal(payload, err)
	}
}

func TestPoolReferenceProbesAllTaskInputsAndWorkerOnlyEligibleInputs(t *testing.T) {
	task := domain.PoolTask{ID: "arm-only", Inputs: []string{"tests/arm-only"}, Platforms: []string{"linux/arm64"}}
	config := poolAccessConfig{Reference: "amd", Include: []string{"src"}, Tools: []string{"shell"}, ToolchainID: "fixture"}
	reference := standProbeRequest(config, poolAccess{ID: "amd"}, []domain.PoolTask{task})
	if !slices.Equal(reference.TaskInputs[task.ID], task.Inputs) || len(reference.TaskPlatforms[task.ID]) != 0 {
		t.Fatal("reference must hash every task even if it cannot execute it", reference)
	}
	worker := standProbeRequest(config, poolAccess{ID: "arm"}, []domain.PoolTask{task})
	if !slices.Equal(worker.TaskPlatforms[task.ID], task.Platforms) {
		t.Fatal("worker must skip incompatible task input probes", worker)
	}
}
