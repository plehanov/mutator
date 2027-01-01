package domain

import "testing"

func TestMutationProfilesValidateReferencesAndLimits(t *testing.T) {
	p := mutationTestPlan()
	r := MutationResources{Cores: 2, Threads: 2, MemoryMiB: 128, Pids: 64, TimeoutSec: 20}
	p.Profiles = map[string]MutationProfile{"small": {Tests: []string{"check"}, Resources: &r}}
	p.Mutants[0].Profile = "small"
	p.Mutants[0].Edits = append(p.Mutants[0].Edits, MutationEdit{Path: "value.txt", Before: "bad", After: "worse"})
	if err := ValidateMutationPlan(p, []string{"change"}); err != nil {
		t.Fatal(err)
	}
	effective := EffectiveMutationProfile(p, "small")
	if effective.Resources != r || len(effective.Tests) != 1 {
		t.Fatal(effective)
	}
	if control := MutationControlResources(p, []string{"change"}); control != r {
		t.Fatal(control)
	}
	p.Mutants[0].Profile = "missing"
	if ValidateMutationPlan(p, []string{"change"}) == nil {
		t.Fatal("unknown profile accepted")
	}
	p.Mutants[0].Profile = "small"
	p.Tests[0].CrashExitCodes = []int{10}
	if ValidateMutationPlan(p, []string{"change"}) == nil {
		t.Fatal("overlapping crash/kill accepted")
	}
}

func TestMutationCacheRequiresExplicitHermeticContract(t *testing.T) {
	p := mutationTestPlan()
	p.Profiles = map[string]MutationProfile{"compiled": {
		Build: [][]string{{"/bin/true"}}, Tests: []string{"check"},
		Cache: &MutationBuildCache{Inputs: []string{"value.txt"}, Outputs: []string{"out.bin"}, Tools: []string{"/bin/true"}},
	}}
	p.Mutants[0].Profile = "compiled"
	if ValidateMutationPlan(p, []string{"change"}) == nil {
		t.Fatal("implicit cache trust accepted")
	}
	profile := p.Profiles["compiled"]
	profile.Cache.Hermetic = true
	if err := ValidateMutationPlan(p, []string{"change"}); err != nil {
		t.Fatal(err)
	}
	profile.Cache.Outputs = []string{"../escape"}
	if ValidateMutationPlan(p, []string{"change"}) == nil {
		t.Fatal("unsafe cache output accepted")
	}
}
