//go:build linux

package infrastructure

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func fixtureMutation(t *testing.T) (domain.MutationPlan, string) {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "project")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "value.txt"), []byte("ok\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p := domain.MutationPlan{Version: 1, Source: source, Include: []string{"value.txt"},
		Build: [][]string{{"/bin/sh", "-c", `test "$(cat value.txt)" != syntax`}},
		Tests: []domain.MutationTest{{ID: "check", Command: []string{"/bin/sh", "-c",
			`v="$(cat value.txt)"; test "$v" != error || exit 11; test "$v" = ok || test "$v" = equiv || exit 10`}, KillExitCodes: []int{10}}},
		Resources: domain.MutationResources{Cores: 1, Threads: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 10}}
	for _, pair := range [][2]string{{"caught", "bad"}, {"compile", "syntax"}, {"broken", "error"}, {"survivor", "ok "}, {"equal", "equiv"}} {
		p.Mutants = append(p.Mutants, domain.Mutation{ID: pair[0], Equivalent: pair[0] == "equal",
			Edits: []domain.MutationEdit{{Path: "value.txt", Before: "ok", After: pair[1]}}})
	}
	// Пробел не меняет проверяемое значение, но меняет байты исходника.
	p.Tests[0].Command[2] = `v="$(cat value.txt | tr -d ' ')"; test "$v" != error || exit 11; test "$v" = ok || test "$v" = equiv || exit 10`
	return p, filepath.Join(root, "run")
}

func TestMutationWorkersClassifyAndPreserveInputs(t *testing.T) {
	p, run := fixtureMutation(t)
	selected := []string{"caught", "compile", "broken", "survivor", "equal"}
	if _, err := PrepareMutation(p, selected, run, "batch"); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteMutation(run, "caught", io.Discard); err == nil {
		t.Fatal("mutant ran before M0")
	}
	control, err := ExecuteMutation(run, "M0", io.Discard)
	if err != nil || control.Status != "baseline_clean" {
		t.Fatal(control, err)
	}
	if err := SaveMutationResult(run, control); err != nil {
		t.Fatal(err)
	}
	for id, status := range map[string]string{
		"caught": "killed", "compile": "build_error", "broken": "test_error",
		"survivor": "survived", "equal": "equivalent",
	} {
		r, err := ExecuteMutation(run, id, io.Discard)
		if err != nil || r.Status != status {
			t.Fatalf("%s: %+v %v", id, r, err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(p.Source, "value.txt"))
	snapshot, _ := os.ReadFile(filepath.Join(run, "snapshot", "value.txt"))
	if string(b) != "ok\n" || string(snapshot) != "ok\n" {
		t.Fatal("original or snapshot changed")
	}
	if _, err := ExecuteMutation(run, "M0", io.Discard); err == nil {
		t.Fatal("worker replay overwrote existing task directory")
	}
	if _, err := PrepareMutation(p, selected, run, "batch"); err == nil {
		t.Fatal("prepare overwrote existing run")
	}
}

func TestMutationPreflightAndTamperedSnapshot(t *testing.T) {
	p, run := fixtureMutation(t)
	p.Mutants[0].Edits[0].Before = "absent"
	if _, err := PrepareMutation(p, []string{"caught"}, run, "batch"); err == nil {
		t.Fatal("missing anchor accepted")
	}
	if _, err := os.Stat(run); !os.IsNotExist(err) {
		t.Fatal("invalid plan published a run")
	}
	p.Mutants[0].Edits[0].Before = "ok"
	if _, err := PrepareMutation(p, []string{"caught"}, run, "batch"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(run, "snapshot", "value.txt"), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteMutation(run, "M0", io.Discard); err == nil {
		t.Fatal("tampered snapshot executed")
	}
}

func TestMutationSnapshotRejectsLinksAndOutsidePaths(t *testing.T) {
	p, run := fixtureMutation(t)
	if err := os.Symlink(p.Source, filepath.Join(p.Source, "link")); err != nil {
		t.Fatal(err)
	}
	p.Include = []string{"link/value.txt"}
	if _, err := PrepareMutation(p, []string{"caught"}, run, "batch"); err == nil {
		t.Fatal("symlink include accepted")
	}
	p.Include = []string{"value.txt"}
	p.Mutants[0].Edits[0].Path = "../outside"
	if _, err := PrepareMutation(p, []string{"caught"}, run, "batch"); err == nil {
		t.Fatal("outside edit accepted")
	}
}

func TestMutationControlFailureAndExplicitTestSubset(t *testing.T) {
	p, run := fixtureMutation(t)
	p.Tests = append(p.Tests, domain.MutationTest{ID: "extra", Command: []string{"/bin/false"}, KillExitCodes: []int{1}})
	p.Mutants[0].Tests = []string{"check"}
	if _, err := PrepareMutation(p, []string{"caught"}, run, "batch"); err != nil {
		t.Fatal(err)
	}
	r, err := ExecuteMutation(run, "M0", io.Discard)
	if err != nil || r.Status != "control_failed" || len(r.TestsRun) != 2 {
		t.Fatal(r, err)
	}
	if err := SaveMutationResult(run, r); err != nil {
		t.Fatal(err)
	}
	if _, err := ExecuteMutation(run, "caught", io.Discard); err == nil {
		t.Fatal("failed M0 did not block mutant")
	}
}
