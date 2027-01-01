package domain

import "sort"

type MutationExecutionProfile struct {
	Build        [][]string          `json:"build"`
	Tests        []MutationTest      `json:"tests"`
	Resources    MutationResources   `json:"resources"`
	Env          map[string]string   `json:"env,omitempty"`
	Cache        *MutationBuildCache `json:"cache,omitempty"`
	BuildTargets []string            `json:"build_targets,omitempty"`
}

func containsMutationTest(tests []string, id string) bool {
	for _, test := range tests {
		if test == id {
			return true
		}
	}
	return false
}

func EffectiveMutationProfile(p MutationPlan, id string) MutationExecutionProfile {
	result := MutationExecutionProfile{Build: p.Build, Tests: p.Tests, Resources: p.Resources, Env: map[string]string{}}
	for k, v := range p.Env {
		result.Env[k] = v
	}
	if id == "" {
		result.BuildTargets = p.BuildTargets
		return result
	}
	profile := p.Profiles[id]
	if len(profile.BuildTargets) != 0 {
		result.Build, result.BuildTargets = nil, profile.BuildTargets
	} else if profile.Build != nil {
		result.Build = profile.Build
	}
	result.Tests = nil
	for _, test := range p.Tests {
		if containsMutationTest(profile.Tests, test.ID) {
			result.Tests = append(result.Tests, test)
		}
	}
	if profile.Resources != nil {
		result.Resources = *profile.Resources
	}
	for k, v := range profile.Env {
		result.Env[k] = v
	}
	result.Cache = profile.Cache
	return result
}

func SelectedMutationProfiles(p MutationPlan, selected []string) []string {
	seen := map[string]bool{}
	mutants := IndexMutations(p)
	for _, id := range selected {
		m, ok := mutants[id]
		if ok {
			seen[m.Profile] = true
		}
	}
	var result []string
	for id := range seen {
		result = append(result, id)
	}
	sort.Strings(result)
	return result
}

func IndexMutations(p MutationPlan) map[string]Mutation {
	mutants := make(map[string]Mutation, len(p.Mutants))
	for _, mutant := range p.Mutants {
		mutants[mutant.ID] = mutant
	}
	return mutants
}

// MutationTestsFor preserves membership; priority moves tests to the front.
func MutationTestsFor(tests []MutationTest, mutant Mutation) []MutationTest {
	if len(mutant.Tests) == 0 && len(mutant.PriorityTests) == 0 {
		return tests
	}
	var selected []MutationTest
	for _, test := range tests {
		if len(mutant.Tests) == 0 || containsMutationTest(mutant.Tests, test.ID) {
			selected = append(selected, test)
		}
	}
	if len(mutant.PriorityTests) == 0 {
		return selected
	}
	priority := make(map[string]int, len(mutant.PriorityTests))
	for i, id := range mutant.PriorityTests {
		priority[id] = i + 1
	}
	sort.SliceStable(selected, func(i, j int) bool {
		a, b := priority[selected[i].ID], priority[selected[j].ID]
		return a != 0 && (b == 0 || a < b)
	})
	return selected
}

// M0 выполняет профили последовательно; каждый компонент лимита покрывает максимум.
func MutationControlResources(p MutationPlan, selected []string) MutationResources {
	var result MutationResources
	for _, id := range SelectedMutationProfiles(p, selected) {
		r := EffectiveMutationProfile(p, id).Resources
		result.Cores = max(result.Cores, r.Cores)
		result.Threads = max(result.Threads, r.Threads)
		result.MemoryMiB = max(result.MemoryMiB, r.MemoryMiB)
		result.Pids = max(result.Pids, r.Pids)
		result.TimeoutSec += r.TimeoutSec
	}
	return result
}
