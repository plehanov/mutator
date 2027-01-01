//go:build linux

package adapters

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func TestExternalPendingIsStatusAndDetachedNeedsExplicitDeliveryChoice(t *testing.T) {
	ws, _, _ := mutationAdapterFixture(t)
	p := domain.ExternalMutationPlan{Version: 1, Command: []string{"/bin/true"}, Dir: ws, SourcePolicy: "engine_managed",
		Resources: domain.MutationResources{Cores: 1, Threads: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 10}}
	config := filepath.Join(ws, "external.json")
	if err := publishJSON(config, p); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := CLI([]string{"mutation", "prepare-external", "--workspace", ws, "--config", config, "--mutants", "change-a"}, &out); err != nil {
		t.Fatal(err)
	}
	var prepared mutationPreparedView
	if err := json.Unmarshal(out.Bytes(), &prepared); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := CLI([]string{"mutation", "report-external", "--workspace", ws, "--run", prepared.Run}, &out); err != nil {
		t.Fatal("pending is not an error", err)
	}
	var report externalFinalReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Complete || report.ExecutionStatus != "pending" || report.ReportURI == "" {
		t.Fatal(report)
	}
	args := map[string]json.RawMessage{}
	args["workspace"], _ = json.Marshal(ws)
	args["run"], _ = json.Marshal(prepared.Run)
	if _, err := callMCP("mutator_mutation_external_report", args); err != nil {
		t.Fatal("MCP marked pending as error", err)
	}
	out.Reset()
	err := CLI([]string{"mutation", "run-external", "--workspace", ws, "--config", config, "--mutants", "change-a", "--detach"}, &out)
	if err == nil || !strings.Contains(err.Error(), "--notify") {
		t.Fatal("silent background mode accepted", err)
	}
	for _, selected := range []string{"", " ", ",,"} {
		err := CLI([]string{"mutation", "run-external", "--workspace", ws, "--config", config, "--mutants", selected}, &out)
		if err == nil {
			t.Fatal("empty run selection accepted")
		}
	}
	if _, err := os.Stat(filepath.Join(prepared.Run, "started")); !os.IsNotExist(err) {
		t.Fatal("validation executed the engine")
	}
}
