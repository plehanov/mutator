//go:build linux

package adapters

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/plehanov/mutator/internal/domain"
)

func TestExternalPrepareReusesWorkspaceAndFinalReportRespectsOOM(t *testing.T) {
	ws, _, _ := mutationAdapterFixture(t)
	mainCatalog := filepath.Join(ws, "configs", "catalog.json")
	before, err := os.ReadFile(mainCatalog)
	if err != nil {
		t.Fatal(err)
	}
	p := domain.ExternalMutationPlan{Version: 1, Command: []string{"/bin/true"},
		Dir: ws, SourcePolicy: "engine_managed",
		Resources: domain.MutationResources{Cores: 1, Threads: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 10}}
	configPath := filepath.Join(ws, "external.json")
	if err := publishJSON(configPath, p); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := CLI([]string{"mutation", "prepare-external", "--workspace", ws,
		"--config", configPath, "--mutants", "change-a"}, &out); err != nil {
		t.Fatal(err)
	}
	var view mutationPreparedView
	if err := json.Unmarshal(out.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(mainCatalog)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("primary workspace catalog changed", err)
	}
	var catalog Catalog
	if err := decodeFile(view.Catalog, &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Tests) != 1 || catalog.Tests[0].WorkspaceMode == "shared" {
		t.Fatal("external bridge enabled shared mode automatically")
	}
	jobs, err := resolveCatalog(catalog, Selection{Tests: []string{"external-mutants"}}, view.Batch)
	if err != nil {
		t.Fatal(err)
	}
	c, err := loadConfig(filepath.Join(ws, "configs", "host.json"))
	if err != nil {
		t.Fatal(err)
	}
	entry := &Entry{Job: jobs[0], Status: "oom", Reason: "memory limit exceeded", Attempt: 1}
	state := State{Version: 1, RunID: "fixture", Config: c, Entries: map[string]*Entry{entry.Job.ID: entry}}
	b, _ := json.Marshal(state)
	if err := atomicBytes(filepath.Join(c.StateDir, "run.json"), b); err != nil {
		t.Fatal(err)
	}
	engine := domain.ExternalMutationReport{Version: 1, Complete: true, Success: true,
		Selected: []string{"change-a"}, Counts: map[string]int64{"baseline_clean": 1, "killed": 1}}
	if err := publishJSON(filepath.Join(view.Run, "report.json"), engine); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	err = externalMutationReportCLI(ws, view.Run, &out)
	if ExitCode(err) != 1 {
		t.Fatal("OOM overridden by a killed result", err)
	}
	var final externalFinalReport
	if err := json.Unmarshal(out.Bytes(), &final); err != nil {
		t.Fatal(err)
	}
	if final.Success || !final.Complete || final.Counts["oom"] != 1 || final.Counts["killed"] != 0 || final.Log == "" {
		t.Fatalf("incorrect final report: %+v", final)
	}
	out.Reset()
	reportDir := filepath.Join(c.StateDir, "scenarios", view.Batch)
	if err := finishScenario(&state, view.Batch, reportDir, time.Now(), true, "", true, &out); ExitCode(err) != 1 {
		t.Fatal(err)
	}
	var summary ScenarioSummary
	if err := json.Unmarshal(out.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(c.StateDir, "artifacts", entry.Job.ID, "attempt-1", "output.log")
	if summary.Logs[entry.Job.ID] != want || summary.ArtifactsDir != filepath.Join(c.StateDir, "artifacts") ||
		len(summary.Failures) != 1 || summary.Failures[0].Log != want {
		t.Fatalf("missing discoverable logs: %+v", summary)
	}
}
