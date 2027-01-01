package domain

import "testing"

func mutationTestPlan() MutationPlan {
	return MutationPlan{Version: 1, Source: "project", Include: []string{"value.txt"},
		Tests:     []MutationTest{{ID: "check", Command: []string{"/bin/true"}, KillExitCodes: []int{10}}},
		Mutants:   []Mutation{{ID: "change", Edits: []MutationEdit{{Path: "value.txt", Before: "ok", After: "bad"}}}},
		Resources: MutationResources{Cores: 1, Threads: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 10}}
}

func TestMutationPlanRejectsImplicitSelectionAndUnsafeEdits(t *testing.T) {
	for _, selection := range [][]string{nil, {}, {"missing"}, {"change", "change"}} {
		if err := ValidateMutationPlan(mutationTestPlan(), selection); err == nil {
			t.Fatalf("accepted selection %v", selection)
		}
	}
	for _, path := range []string{"../outside", "/absolute", "a/../b", ".", "a\\b"} {
		p := mutationTestPlan()
		p.Mutants[0].Edits[0].Path = path
		if err := ValidateMutationPlan(p, []string{"change"}); err == nil {
			t.Fatalf("accepted path %s", path)
		}
	}
	p := mutationTestPlan()
	p.Tests[0].KillExitCodes = []int{0, 137}
	if err := ValidateMutationPlan(p, []string{"change"}); err == nil {
		t.Fatal("accepted success or signal as a kill")
	}
	p = mutationTestPlan()
	if err := ValidateMutationPlan(p, []string{"change"}); err != nil {
		t.Fatal(err)
	}
}

func TestMutationRequiresExactNonNoopAnchor(t *testing.T) {
	edit := MutationEdit{Before: "ok", After: "bad"}
	for _, input := range []string{"missing", "ok ok"} {
		if _, err := ApplyMutation(input, edit); err == nil {
			t.Fatalf("accepted %q", input)
		}
	}
	if got, err := ApplyMutation("value=ok", edit); err != nil || got != "value=bad" {
		t.Fatal(got, err)
	}
	edit.After = edit.Before
	if _, err := ApplyMutation("ok", edit); err == nil {
		t.Fatal("accepted no-op")
	}
}
