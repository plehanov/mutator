//go:build linux

package adapters

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

func mutationAdapterFixture(t *testing.T) (string, string, domain.MutationPlan) {
	t.Helper()
	ws := t.TempDir()
	var out bytes.Buffer
	if err := CLI([]string{"init", "--workspace", ws}, &out); err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, "value"), []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	p := domain.MutationPlan{Version: 1, Source: source, Include: []string{"value"},
		Tests:     []domain.MutationTest{{ID: "check", Command: []string{"/bin/true"}, KillExitCodes: []int{10}}},
		Mutants:   []domain.Mutation{{ID: "edit", Edits: []domain.MutationEdit{{Path: "value", Before: "before", After: "after"}}}},
		Resources: domain.MutationResources{Cores: 1, Threads: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 10}}
	plan := filepath.Join(ws, "plan.json")
	if err := publishJSON(plan, p); err != nil {
		t.Fatal(err)
	}
	return ws, plan, p
}

func TestMutationCLIAndMCPPrepareGateOnM0(t *testing.T) {
	ws, plan, _ := mutationAdapterFixture(t)
	var out bytes.Buffer
	if err := CLI([]string{"mutation", "validate", "--workspace", ws, "--plan", plan}, &out); err == nil {
		t.Fatal("empty selection accepted")
	}
	out.Reset()
	if err := CLI([]string{"mutation", "validate", "--workspace", ws, "--plan", plan, "--mutants", "edit"}, &out); err != nil {
		t.Fatal(err)
	}
	args := map[string]json.RawMessage{}
	for k, v := range map[string]string{"workspace": ws, "plan": plan, "mutants": "edit"} {
		args[k], _ = json.Marshal(v)
	}
	result, err := callMCP("mutator_mutation_prepare", args)
	if err != nil {
		t.Fatal(err)
	}
	var view mutationPreparedView
	if err := json.Unmarshal([]byte(result), &view); err != nil {
		t.Fatal(err)
	}
	var catalog Catalog
	if err := decodeFile(view.Catalog, &catalog); err != nil {
		t.Fatal(err)
	}
	if len(catalog.Tests) != 2 || catalog.Tests[0].ID != "M0" ||
		len(catalog.Tests[1].DependsOn) != 1 || catalog.Tests[1].DependsOn[0] != "M0" {
		t.Fatalf("missing M0 gate: %+v", catalog)
	}
	if catalog.Tests[0].Dir == catalog.Tests[1].Dir {
		t.Fatal("workers share a working directory")
	}
	// Подготовка не запустила команды и не создала предметных результатов.
	if _, err := os.Stat(filepath.Join(view.Run, "results")); !os.IsNotExist(err) {
		t.Fatal("prepare executed workers")
	}
}

func TestMutationReportPrefersOOMAndComparesOnlySelected(t *testing.T) {
	ws, _, p := mutationAdapterFixture(t)
	c, err := loadConfig(filepath.Join(ws, "configs/host.json"))
	if err != nil {
		t.Fatal(err)
	}
	view, err := prepareMutationScenario(c, p, []string{"edit"})
	if err != nil {
		t.Fatal(err)
	}
	for _, result := range []infrastructure.MutationResult{
		{ID: "M0", Status: "baseline_clean"},
		{ID: "edit", Status: "killed"},
	} {
		if err := infrastructure.SaveMutationResult(view.Run, result); err != nil {
			t.Fatal(err)
		}
	}
	var catalog Catalog
	if err := decodeFile(view.Catalog, &catalog); err != nil {
		t.Fatal(err)
	}
	jobs, err := resolveCatalog(catalog, Selection{Tests: []string{"M0", "edit"}}, view.Batch)
	if err != nil {
		t.Fatal(err)
	}
	state := State{Version: 1, RunID: "fixture", Config: c, Entries: map[string]*Entry{}}
	for _, job := range jobs {
		entry := &Entry{Job: job, Status: "succeeded"}
		if job.TestID == "edit" {
			entry.Status, entry.Reason = "oom", "memory limit exceeded"
		}
		state.Entries[job.ID] = entry
	}
	b, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := atomicBytes(filepath.Join(c.StateDir, "run.json"), b); err != nil {
		t.Fatal(err)
	}
	previous := mutationReport{Version: 1, Complete: true, Selected: []string{"edit", "older"},
		Results: map[string]infrastructure.MutationResult{"edit": {ID: "edit", Status: "killed"}, "older": {ID: "older", Status: "survived"}}}
	baseline := filepath.Join(ws, "previous.json")
	if err := publishJSON(baseline, previous); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = writeMutationReport(ws, view.Run, baseline, &out)
	if ExitCode(err) != 1 {
		t.Fatalf("expected failed report, got %v", err)
	}
	var report mutationReport
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Success || !report.Complete || report.Results["edit"].Status != "oom" ||
		len(report.Changed) != 1 || len(report.NotSelected) != 1 || report.NotSelected[0] != "older" {
		t.Fatalf("incorrect report: %+v", report)
	}
	if _, exists := report.Results["older"]; exists {
		t.Fatal("unselected mutant received a current result")
	}
}
