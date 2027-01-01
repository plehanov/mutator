package domain

import (
	"slices"
	"strings"
	"testing"
)

func TestMutationBuildOrderSelectsAndDeduplicatesDependencyClosure(t *testing.T) {
	steps := map[string]MutationBuildStep{
		"base": {}, "left": {DependsOn: []string{"base"}}, "right": {DependsOn: []string{"base"}}, "unused": {},
	}
	order, err := MutationBuildOrder(steps, []string{"left", "right"})
	if err != nil || !slices.Equal(order, []string{"base", "left", "right"}) {
		t.Fatal(order, err)
	}
	steps["base"] = MutationBuildStep{DependsOn: []string{"right"}}
	if _, err := MutationBuildOrder(steps, []string{"left"}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatal(err)
	}
}

func TestMutationBuildGraphRejectsArtifactPathCollisions(t *testing.T) {
	p := mutationTestPlan()
	p.Build = nil
	p.BuildTargets = []string{"one", "two"}
	step := func(output string) MutationBuildStep {
		return MutationBuildStep{Commands: [][]string{{"/bin/true"}},
			MutationBuildCache: MutationBuildCache{Hermetic: true, Inputs: []string{"value.txt"}, Outputs: []string{output}, Tools: []string{"/bin/true"}}}
	}
	p.BuildSteps = map[string]MutationBuildStep{"one": step("out/tree"), "two": step("out/tree/file")}
	if err := ValidateMutationPlan(p, []string{"change"}); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatal(err)
	}
	p.BuildSteps["two"] = step("out/other")
	if err := ValidateMutationPlan(p, []string{"change"}); err != nil {
		t.Fatal(err)
	}
	p.BuildTargets = append(p.BuildTargets, "missing")
	if err := ValidateMutationPlan(p, []string{"change"}); err == nil || !strings.Contains(err.Error(), "unknown build step") {
		t.Fatal(err)
	}
}
