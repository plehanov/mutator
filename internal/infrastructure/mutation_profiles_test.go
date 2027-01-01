//go:build linux

package infrastructure

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func cachedMutationFixture(t *testing.T) (domain.MutationPlan, string) {
	t.Helper()
	p, run := fixtureMutation(t)
	for file, contents := range map[string]string{
		"compile.txt": "stable\n",
		"build.sh":    "cat compile.txt > compiled.out\n",
	} {
		if err := os.WriteFile(filepath.Join(p.Source, file), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		p.Include = append(p.Include, file)
	}
	p.Profiles = map[string]domain.MutationProfile{"compiled": {
		Build: [][]string{{"/bin/sh", "build.sh"}},
		Tests: []string{"check"},
		Cache: &domain.MutationBuildCache{Hermetic: true, Inputs: []string{"compile.txt", "build.sh"}, Outputs: []string{"compiled.out"}, Tools: []string{"/bin/sh"}},
	}}
	p.Tests[0].Command[2] = `test "$(cat compiled.out)" = stable || exit 10; ` + p.Tests[0].Command[2]
	for i := range p.Mutants {
		p.Mutants[i].Profile = "compiled"
	}
	p.Mutants = append(p.Mutants, domain.Mutation{ID: "input-change", Profile: "compiled", Edits: []domain.MutationEdit{{Path: "compile.txt", Before: "stable", After: "changed"}}})
	return p, run
}

func runMutationControl(t *testing.T, p domain.MutationPlan, selected []string, run string) MutationResult {
	t.Helper()
	if _, err := PrepareMutation(p, selected, run, "batch"); err != nil {
		t.Fatal(err)
	}
	control, err := ExecuteMutation(run, "M0", io.Discard)
	if err != nil || control.Status != "baseline_clean" {
		t.Fatal(control, err)
	}
	if err := SaveMutationResult(run, control); err != nil {
		t.Fatal(err)
	}
	return control
}

func TestMutationSequentialEditsUseIntermediateContents(t *testing.T) {
	p, run := fixtureMutation(t)
	p.Mutants[0].Edits = []domain.MutationEdit{
		{Path: "value.txt", Before: "ok", After: "intermediate"},
		{Path: "value.txt", Before: "intermediate", After: "bad"},
	}
	runMutationControl(t, p, []string{"caught"}, run)
	r, err := ExecuteMutation(run, "caught", io.Discard)
	if err != nil || r.Status != "killed" {
		t.Fatal(r, err)
	}
	p.Mutants[0].Edits[1].Before = "ok"
	if _, err := ValidateMutationInputs(p, []string{"caught"}); err == nil {
		t.Fatal("stale second anchor accepted")
	}
}

func TestMutationCacheReusesUnchangedBuildAndInvalidatesInputs(t *testing.T) {
	p, run := cachedMutationFixture(t)
	control := runMutationControl(t, p, []string{"caught", "input-change"}, run)
	if control.CacheMisses != 1 || control.CacheHits != 0 {
		t.Fatal(control)
	}
	r, err := ExecuteMutation(run, "caught", io.Discard)
	if err != nil || r.Status != "killed" || r.CacheHits != 1 {
		t.Fatal(r, err)
	}
	r, err = ExecuteMutation(run, "input-change", io.Discard)
	if err != nil || r.Status != "killed" || r.CacheMisses != 1 {
		t.Fatal(r, err)
	}
	original, _ := os.ReadFile(filepath.Join(p.Source, "compile.txt"))
	if string(original) != "stable\n" {
		t.Fatal("source changed")
	}
}

func TestMutationCacheCorruptionIsNotAValidHit(t *testing.T) {
	p, run := cachedMutationFixture(t)
	runMutationControl(t, p, []string{"caught"}, run)
	artifacts, err := filepath.Glob(filepath.Join(run, "build-cache", "*", "artifacts", "compiled.out"))
	if err != nil || len(artifacts) != 1 {
		t.Fatal(artifacts, err)
	}
	if err := os.Chmod(artifacts[0], 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(artifacts[0], []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := ExecuteMutation(run, "caught", io.Discard)
	if err != nil || r.Status != "infrastructure_error" || !strings.Contains(r.Reason, "hash mismatch") {
		t.Fatal(r, err)
	}
}

func TestMutationCacheCannotReadUndeclaredRelativeInputs(t *testing.T) {
	p, run := cachedMutationFixture(t)
	profile := p.Profiles["compiled"]
	profile.Build = [][]string{{"/bin/sh", "-c", "cat value.txt > compiled.out"}}
	p.Profiles["compiled"] = profile
	if _, err := PrepareMutation(p, []string{"caught"}, run, "batch"); err != nil {
		t.Fatal(err)
	}
	r, err := ExecuteMutation(run, "M0", io.Discard)
	if err != nil || r.Status != "build_error" {
		t.Fatal("undeclared build input visible", r, err)
	}
}

func TestMutationProfilesHaveIndependentControls(t *testing.T) {
	p, run := fixtureMutation(t)
	p.Tests = []domain.MutationTest{
		{ID: "a", Command: []string{"/bin/sh", "-c", "test \"$(cat value.txt)\" = ok && echo dirty > value.txt"}, KillExitCodes: []int{10}},
		{ID: "b", Command: []string{"/bin/sh", "-c", "test \"$(cat value.txt)\" = ok"}, KillExitCodes: []int{10}},
	}
	p.Build = nil
	p.Profiles = map[string]domain.MutationProfile{"first": {Tests: []string{"a"}}, "second": {Tests: []string{"b"}}}
	p.Mutants[0].Profile = "first"
	p.Mutants[1].Profile = "second"
	control := runMutationControl(t, p, []string{"caught", "compile"}, run)
	if len(control.ProfilesRun) != 2 || len(control.TestsRun) != 2 {
		t.Fatal(control)
	}
}

func TestMutationDeclaredCrashIsNotKilled(t *testing.T) {
	p, run := fixtureMutation(t)
	p.Tests[0].CrashExitCodes = []int{11}
	runMutationControl(t, p, []string{"broken"}, run)
	r, err := ExecuteMutation(run, "broken", io.Discard)
	if err != nil || r.Status != "test_crash" || r.FailureKind != "declared_crash" {
		t.Fatal(r, err)
	}
}

func TestMutationConcurrentMissesCannotPublishArtifacts(t *testing.T) {
	p, run := cachedMutationFixture(t)
	copyOfInputChange := p.Mutants[len(p.Mutants)-1]
	copyOfInputChange.ID = "second-input-change"
	p.Mutants = append(p.Mutants, copyOfInputChange)
	ids := []string{"input-change", "second-input-change"}
	runMutationControl(t, p, ids, run)
	type outcome struct {
		result MutationResult
		err    error
	}
	outcomes := make(chan outcome, len(ids))
	for _, id := range ids {
		go func() {
			r, err := ExecuteMutation(run, id, io.Discard)
			outcomes <- outcome{r, err}
		}()
	}
	hits := 0
	for range ids {
		o := <-outcomes
		if o.err != nil || o.result.Status != "killed" {
			t.Fatal(o)
		}
		hits += o.result.CacheHits
	}
	if hits != 0 {
		t.Fatalf("mutated builds shared artifacts: %d hits", hits)
	}
}

func TestMutationRejectsChangedCacheTool(t *testing.T) {
	p, run := cachedMutationFixture(t)
	tool := filepath.Join(filepath.Dir(p.Source), "compiler")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\ncat compile.txt > compiled.out\n"), 0700); err != nil {
		t.Fatal(err)
	}
	profile := p.Profiles["compiled"]
	profile.Build = [][]string{{tool}}
	p.Profiles["compiled"] = profile
	runMutationControl(t, p, []string{"caught"}, run)
	if err := os.WriteFile(tool, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	r, err := ExecuteMutation(run, "caught", io.Discard)
	if err != nil || r.Status != "infrastructure_error" || !strings.Contains(r.Reason, "tool changed") {
		t.Fatal(r, err)
	}
}
