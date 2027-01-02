//go:build linux

package adapters

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

// A subprocess with the real CLI framing and receiver, but no host resource
// controller: deployment transport tests must not depend on a user's runner.
func TestPoolDeploymentSubprocess(t *testing.T) {
	if os.Getenv("MUTATOR_DEPLOYMENT_TEST") != "1" {
		return
	}
	result, err := infrastructure.ReceivePoolDeployment(os.Stdin, func(infrastructure.PoolSyncRequest) (io.Closer, error) {
		return io.NopCloser(strings.NewReader("")), nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	json.NewEncoder(os.Stdout).Encode(result)
	os.Exit(0)
}

func TestPoolSyncCLIAndMCPTransport(t *testing.T) {
	t.Setenv("MUTATOR_DEPLOYMENT_TEST", "1")
	root := t.TempDir()
	local := filepath.Join(root, "local")
	if err := os.MkdirAll(local, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "input.txt"), []byte("same snapshot"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "other-arch.txt"), []byte("reference keeps every task input"), 0600); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	worker := filepath.Join(root, "worker")
	script := "#!/bin/sh\nexec '" + strings.ReplaceAll(exe, "'", "'\\''") + "' -test.run='^TestPoolDeploymentSubprocess$'\n"
	if err := os.WriteFile(worker, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	// Exercise SSH argv and stdin without contacting any real machine.
	ssh := `#!/bin/sh
case "$*" in
  *StrictHostKeyChecking=yes*ForwardAgent=no*) ;;
  *) exit 91 ;;
esac
while [ "$#" -gt 1 ]; do shift; done
exec sh -c "$1"
`
	if err := os.WriteFile(filepath.Join(root, "ssh"), []byte(ssh), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
	config := poolAccessConfig{Version: 1, Reference: "one", Include: []string{"input.txt"}, Tools: []string{"sh"}, ToolchainID: "test",
		Machines: []poolAccess{
			{ID: "one", Source: filepath.Join(root, "one"), Workspace: filepath.Join(root, "checks-one"), Mutator: worker},
			{ID: "two", SSH: "test-stand", Source: filepath.Join(root, "two"), Workspace: filepath.Join(root, "checks-two"), Mutator: worker},
			{ID: "off", Disabled: true, Source: filepath.Join(root, "off"), Workspace: filepath.Join(root, "checks-off"), Mutator: worker},
		}}
	configPath, workloadPath := filepath.Join(root, "access.json"), filepath.Join(root, "workload.json")
	if err := publishJSON(configPath, config); err != nil {
		t.Fatal(err)
	}
	otherArch := "linux/arm64"
	if runtime.GOARCH == "arm64" {
		otherArch = "linux/amd64"
	}
	if err := publishJSON(workloadPath, map[string]any{"version": 1, "tasks": []domain.PoolTask{
		{ID: "check"}, {ID: "other", Inputs: []string{"other-arch.txt"}, Platforms: []string{otherArch}},
	}}); err != nil {
		t.Fatal(err)
	}
	argv := []string{"pool", "sync", "--config", configPath, "--workload", workloadPath, "--source", local, "--dataset", "test"}
	var output bytes.Buffer
	if err := CLI(append(append([]string{}, argv...), "--dry-run"), &output); err != nil {
		t.Fatalf("preview: %v %s", err, output.String())
	}
	if !strings.Contains(output.String(), "needs_sync") {
		t.Fatal(output.String())
	}
	output.Reset()
	if err := CLI(argv, &output); err != nil {
		t.Fatalf("sync: %v %s", err, output.String())
	}
	for _, machine := range config.Machines[:2] {
		got, err := os.ReadFile(filepath.Join(machine.Source, "input.txt"))
		if err != nil || string(got) != "same snapshot" {
			t.Fatalf("stand %s: %q %v", machine.ID, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(config.Machines[0].Source, "other-arch.txt")); err != nil {
		t.Fatal("reference lacks other-platform task inputs", err)
	}
	if _, err := os.Stat(filepath.Join(config.Machines[1].Source, "other-arch.txt")); !os.IsNotExist(err) {
		t.Fatal("peer received inputs for an ineligible platform", err)
	}
	args := map[string]json.RawMessage{}
	for k, v := range map[string]string{"workspace": root, "config": configPath, "workload": workloadPath, "source": local, "dataset": "test"} {
		args[k], _ = json.Marshal(v)
	}
	text, err := callMCP("mutator_pool_sync", args)
	if err != nil || strings.Count(text, "unchanged") != 2 {
		t.Fatalf("MCP repeat: %s %v", text, err)
	}
	delete(args, "workload")
	delete(args, "source")
	text, err = callMCP("mutator_pool_clean", args)
	if err != nil || strings.Count(text, "cleaned") != 2 {
		t.Fatalf("MCP clean: %s %v", text, err)
	}
	if _, err := os.Stat(filepath.Join(local, "input.txt")); err != nil {
		t.Fatal("local input was removed", err)
	}
}

func TestPoolDeploymentIdleRejectsPendingWork(t *testing.T) {
	for _, kind := range []string{"idle", "queued", "running", "batch", "admission", "job", "malformed", "finished"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			job := Job{Version: 1, ID: "batch.work", Batch: "batch", Profile: "test",
				Command: []string{"/usr/bin/true"}, Dir: root, Cores: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 30}
			manifest := BatchManifest{Version: 1, ID: "batch", Jobs: []Job{job}}
			switch kind {
			case "queued", "running", "finished":
				status := kind
				if kind == "finished" {
					status = "succeeded"
				}
				if err := publishJSON(filepath.Join(root, "run.json"), &State{Version: 1, RunID: "test",
					Entries: map[string]*Entry{job.ID: {Job: job, Status: status}}}); err != nil {
					t.Fatal(err)
				}
				if kind == "finished" {
					if err := publishJSON(filepath.Join(root, "batches", "batch.json"), manifest); err != nil {
						t.Fatal(err)
					}
				}
			case "batch":
				if err := publishJSON(filepath.Join(root, "batches", "batch.json"), manifest); err != nil {
					t.Fatal(err)
				}
			case "admission":
				if err := publishJSON(filepath.Join(root, "pool", "attempts", "batch", "admission.json"), manifest); err != nil {
					t.Fatal(err)
				}
			case "job":
				if err := publishJSON(filepath.Join(root, "jobs", job.ID+".json"), job); err != nil {
					t.Fatal(err)
				}
			case "malformed":
				if err := publishJSON(filepath.Join(root, "batches", "batch.json"), map[string]any{}); err != nil {
					t.Fatal(err)
				}
			}
			err := poolDeploymentIdle(root)
			wantIdle := kind == "idle" || kind == "finished"
			if (err == nil) != wantIdle {
				t.Fatalf("%s idle=%v: %v", kind, wantIdle, err)
			}
		})
	}
}

func TestPoolSyncSchemaAndMCPValidation(t *testing.T) {
	for _, tool := range mcpTools() {
		spec := tool.(map[string]any)
		name := spec["name"].(string)
		if name != "mutator_pool_sync" && name != "mutator_pool_clean" {
			continue
		}
		schema := spec["inputSchema"].(map[string]any)
		if schema["properties"].(map[string]any)["dry_run"] == nil {
			t.Fatalf("%s lacks dry_run", name)
		}
		if !spec["annotations"].(map[string]any)["destructiveHint"].(bool) {
			t.Fatalf("%s does not advertise writes", name)
		}
	}
	args := map[string]json.RawMessage{"workspace": json.RawMessage(`"/srv/checks"`), "config": json.RawMessage(`"relative"`)}
	if _, err := callMCP("mutator_pool_clean", args); err == nil {
		t.Fatal("MCP accepted a relative config path")
	}
}
