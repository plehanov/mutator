//go:build linux

package infrastructure

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func graphBuildFixture(t *testing.T) (domain.MutationPlan, string) {
	t.Helper()
	p, run := fixtureMutation(t)
	if err := os.WriteFile(filepath.Join(p.Source, "fixed.txt"), []byte("stable\n"), 0600); err != nil {
		t.Fatal(err)
	}
	p.Include = append(p.Include, "fixed.txt")
	p.Build = nil
	p.BuildSteps = map[string]domain.MutationBuildStep{
		"compile": {Commands: [][]string{{"/bin/sh", "-c", `mkdir out && cat value.txt > out/base`}},
			MutationBuildCache: domain.MutationBuildCache{Hermetic: true, Inputs: []string{"value.txt"}, Outputs: []string{"out/base"}, Tools: []string{"/bin/cat"}}},
		"link": {Commands: [][]string{{"/bin/sh", "-c", `cat out/base > out/linked`}}, DependsOn: []string{"compile"},
			MutationBuildCache: domain.MutationBuildCache{Hermetic: true, Outputs: []string{"out/linked"}, Tools: []string{"/bin/cat"}}},
		"fixed": {Commands: [][]string{{"/bin/sh", "-c", `mkdir out && cat fixed.txt > out/fixed`}},
			MutationBuildCache: domain.MutationBuildCache{Hermetic: true, Inputs: []string{"fixed.txt"}, Outputs: []string{"out/fixed"}, Tools: []string{"/bin/cat"}}},
	}
	p.Tests = []domain.MutationTest{
		{ID: "full", Command: []string{"/bin/sh", "-c", `test "$(cat out/fixed)" = stable || exit 12; test "$(cat out/linked)" = ok || exit 10`}, KillExitCodes: []int{10}},
		{ID: "small", Command: []string{"/bin/sh", "-c", `test "$(cat out/base)" = ok || exit 12; test "$(cat out/fixed)" = stable || exit 10`}, KillExitCodes: []int{10}},
	}
	p.Profiles = map[string]domain.MutationProfile{
		"full":  {BuildTargets: []string{"link", "fixed"}, Tests: []string{"full"}},
		"small": {BuildTargets: []string{"compile", "fixed"}, Tests: []string{"small"}},
	}
	p.Mutants = []domain.Mutation{
		{ID: "logic", Profile: "full", Edits: []domain.MutationEdit{{Path: "value.txt", Before: "ok", After: "bad"}}},
		{ID: "constant", Profile: "small", Edits: []domain.MutationEdit{{Path: "fixed.txt", Before: "stable", After: "changed"}}},
	}
	return p, run
}

func TestMutationBuildGraphSharesCleanStepsAndPropagatesChanges(t *testing.T) {
	p, run := graphBuildFixture(t)
	control := runMutationControl(t, p, []string{"logic", "constant"}, run)
	if control.CacheMisses != 3 || control.CacheHits != 2 || len(control.BuildSteps) != 5 {
		t.Fatalf("%+v", control)
	}
	if !control.BuildSteps[3].CacheHit || control.BuildSteps[3].ID != "compile" {
		t.Fatal(control.BuildSteps)
	}
	logic, err := ExecuteMutation(run, "logic", io.Discard)
	if err != nil || logic.Status != "killed" || logic.CacheMisses != 2 || logic.CacheHits != 1 {
		t.Fatal(logic, err)
	}
	constant, err := ExecuteMutation(run, "constant", io.Discard)
	if err != nil || constant.Status != "killed" || constant.CacheMisses != 1 || constant.CacheHits != 1 {
		t.Fatal(constant, err)
	}
	// No mutated build may populate the shared control cache.
	entries, err := os.ReadDir(filepath.Join(run, "build-cache"))
	if err != nil || len(entries) != 3 {
		t.Fatal(entries, err)
	}
}

func TestMutationBuildGraphStopsBeforeConsumersOnBuildFailure(t *testing.T) {
	p, run := graphBuildFixture(t)
	b := p.BuildSteps["compile"]
	b.Commands[0][2] = `test "$(cat value.txt)" = ok || exit 7; mkdir out && cat value.txt > out/base`
	p.BuildSteps["compile"] = b
	runMutationControl(t, p, []string{"logic"}, run)
	r, err := ExecuteMutation(run, "logic", io.Discard)
	if err != nil || r.Status != "build_error" || r.ExitCode != 7 || len(r.BuildSteps) != 1 ||
		r.BuildSteps[0].ID != "compile" || len(r.TestsRun) != 0 {
		t.Fatal(r, err)
	}
}

func TestMutationBuildGraphDoesNotImportUnlistedPrerequisite(t *testing.T) {
	p, run := graphBuildFixture(t)
	step := p.BuildSteps["link"]
	step.DependsOn = nil
	step.Inputs = []string{"value.txt"}
	p.BuildSteps["link"] = step
	profile := p.Profiles["full"]
	profile.BuildTargets = []string{"compile", "link"}
	p.Profiles["full"] = profile
	if _, err := PrepareMutation(p, []string{"logic"}, run, "batch"); err != nil {
		t.Fatal(err)
	}
	r, err := ExecuteMutation(run, "M0", io.Discard)
	if err != nil || r.Status != "build_error" || len(r.BuildSteps) != 2 ||
		!slices.Equal(r.TestsRun, []string(nil)) {
		t.Fatal(r, err)
	}
}
