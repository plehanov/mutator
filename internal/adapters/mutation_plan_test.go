//go:build linux

package adapters

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

func TestMutationPlanExplicitChangesArePreviewOnly(t *testing.T) {
	ws, path, plan := mutationAdapterFixture(t)
	args := map[string]json.RawMessage{}
	args["workspace"], _ = json.Marshal(ws)
	args["plan"], _ = json.Marshal(path)
	args["changed"] = json.RawMessage(`["value"]`)
	text, err := callMCP("mutator_mutation_plan", args)
	if err != nil {
		t.Fatal(err)
	}
	var result infrastructure.MutationProposal
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	if !result.Ready || !slices.Equal(result.Selected, []string{"edit"}) ||
		len(result.Candidates) != 1 || !slices.Equal(result.Candidates[0].Tests, []string{"check"}) {
		t.Fatalf("%+v", result)
	}
	if _, err := os.Stat(filepath.Join(ws, "out")); !os.IsNotExist(err) {
		t.Fatalf("preview created run state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(plan.Source, "value"), []byte("different"), 0600); err != nil {
		t.Fatal(err)
	}
	text, err = callMCP("mutator_mutation_plan", args)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil || result.Ready || result.ValidationError == "" {
		t.Fatalf("stale anchor not flagged: %+v (%v)", result, err)
	}
	args["changed"] = json.RawMessage(`["../outside"]`)
	if _, err := callMCP("mutator_mutation_plan", args); err == nil {
		t.Fatal("unsafe path accepted")
	}
}

func TestMutationPlanGitChangesFromNestedSource(t *testing.T) {
	ws, path, plan := mutationAdapterFixture(t)
	repo := t.TempDir()
	source := filepath.Join(repo, "src")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	plan.Source = source
	special := "space and\nnewline"
	plan.Include = []string{"value", special, "deleted"}
	plan.Mutants = append(plan.Mutants, domain.Mutation{ID: "second", Edits: []domain.MutationEdit{{Path: special, Before: "before", After: "after"}}})
	for _, name := range plan.Include {
		if err := os.WriteFile(filepath.Join(source, name), []byte("before"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "outside"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, config, 0600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", "--", ".")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false", "commit", "-qm", "fixture")
	if err := os.WriteFile(filepath.Join(source, "value"), []byte("before staged"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "--", "src/value")
	if err := os.WriteFile(filepath.Join(source, special), []byte("before unstaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "untracked"), []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "outside"), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(source, "deleted")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := CLI([]string{"mutation", "plan", "--workspace", ws, "--plan", path, "--base", "HEAD"}, &out); err != nil {
		t.Fatal(err)
	}
	var result infrastructure.MutationProposal
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.BaseCommit == "" || result.Ready || !slices.Equal(result.Selected, []string{"edit", "second"}) ||
		!slices.Equal(result.Changed, []string{"deleted", special, "untracked", "value"}) ||
		!slices.Equal(result.Unmatched, []string{"deleted", "untracked"}) || !slices.Equal(result.Deleted, []string{"deleted"}) {
		t.Fatalf("%+v", result)
	}
	out.Reset()
	if err := CLI([]string{"mutation", "plan", "--workspace", ws, "--plan", path, "--changed", "untracked"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Ready || len(result.Selected) != 0 {
		t.Fatalf("unmatched change selected tests: %+v (%v)", result, err)
	}
}
