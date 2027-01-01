package domain

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// MutationPlan описывает клиентский способ сборки и проверки, а не язык проекта.
type MutationPlan struct {
	Version        int                          `json:"version"`
	Source         string                       `json:"source"`
	Include        []string                     `json:"include"`
	Exclude        []string                     `json:"exclude,omitempty"`
	MaxSnapshotMiB int64                        `json:"max_snapshot_mib,omitempty"`
	Build          [][]string                   `json:"build,omitempty"`
	Tests          []MutationTest               `json:"tests"`
	Mutants        []Mutation                   `json:"mutants"`
	Resources      MutationResources            `json:"resources"`
	Env            map[string]string            `json:"env,omitempty"`
	Profiles       map[string]MutationProfile   `json:"profiles,omitempty"`
	BuildSteps     map[string]MutationBuildStep `json:"build_steps,omitempty"`
	BuildTargets   []string                     `json:"build_targets,omitempty"`
}

// MutationProfile выбирает данные исполнения, а не клиентский исполнитель.
type MutationProfile struct {
	Build        [][]string          `json:"build,omitempty"`
	Tests        []string            `json:"tests"`
	Resources    *MutationResources  `json:"resources,omitempty"`
	Env          map[string]string   `json:"env,omitempty"`
	Cache        *MutationBuildCache `json:"cache,omitempty"`
	BuildTargets []string            `json:"build_targets,omitempty"`
}

// MutationBuildStep consumes snapshot inputs and artifacts from direct dependencies.
type MutationBuildStep struct {
	Commands  [][]string `json:"commands"`
	DependsOn []string   `json:"depends_on,omitempty"`
	MutationBuildCache
}

// Cache — явный контракт доверенной герметичной сборки. В её cwd только Inputs.
type MutationBuildCache struct {
	Hermetic bool     `json:"hermetic"`
	Inputs   []string `json:"inputs"`
	Outputs  []string `json:"outputs"`
	Tools    []string `json:"tools"`
}

type MutationResources struct {
	Cores      int   `json:"cores"`
	Threads    int   `json:"threads"`
	MemoryMiB  int64 `json:"memory_mib"`
	Pids       int   `json:"pids"`
	TimeoutSec int   `json:"timeout_sec"`
}

type MutationTest struct {
	ID             string   `json:"id"`
	Command        []string `json:"command"`
	KillExitCodes  []int    `json:"kill_exit_codes"`
	CrashExitCodes []int    `json:"crash_exit_codes,omitempty"`
}

type Mutation struct {
	ID            string         `json:"id"`
	Edits         []MutationEdit `json:"edits"`
	Tests         []string       `json:"tests,omitempty"`
	Equivalent    bool           `json:"equivalent,omitempty"`
	Profile       string         `json:"profile,omitempty"`
	PriorityTests []string       `json:"priority_tests,omitempty"`
}

type MutationEdit struct {
	Path   string `json:"path"`
	Before string `json:"before"`
	After  string `json:"after"`
}

func MutationRelativePath(s string) bool {
	return s != "" && s != "." && !strings.ContainsAny(s, "\\\x00") &&
		!strings.HasPrefix(s, "/") && path.Clean(s) == s &&
		s != ".." && !strings.HasPrefix(s, "../")
}

func ValidateMutationPlan(p MutationPlan, selected []string) error {
	if p.Version != 1 || p.Source == "" || len(p.Include) == 0 || len(p.Tests) == 0 {
		return errors.New("mutation plan requires version=1, source, include and tests")
	}
	if p.MaxSnapshotMiB < 0 || p.MaxSnapshotMiB > 16384 {
		return errors.New("max_snapshot_mib must be 0..16384 (0 means 256)")
	}
	for _, s := range append(append([]string{}, p.Include...), p.Exclude...) {
		if !MutationRelativePath(s) {
			return fmt.Errorf("unsafe include/exclude path: %q", s)
		}
	}
	commandOK := func(c []string) bool {
		if len(c) == 0 || c[0] == "" {
			return false
		}
		for _, arg := range c {
			if strings.ContainsRune(arg, 0) {
				return false
			}
		}
		return true
	}
	for _, c := range p.Build {
		if !commandOK(c) {
			return errors.New("build commands must be nonempty argument arrays")
		}
	}
	if err := validateMutationBuildGraph(p, commandOK); err != nil {
		return err
	}
	tests := map[string]bool{}
	for _, t := range p.Tests {
		if !SafeID(t.ID) || tests[t.ID] || !commandOK(t.Command) || len(t.KillExitCodes) == 0 {
			return errors.New("tests require unique safe IDs, commands and explicit kill_exit_codes")
		}
		tests[t.ID] = true
		codes := map[int]bool{}
		for _, code := range append(append([]int{}, t.KillExitCodes...), t.CrashExitCodes...) {
			// Коды сигналов и типовые ошибки shell не доказывают провал проверки.
			if code < 1 || code > 125 || codes[code] {
				return errors.New("test exit codes must be distinct and in 1..125")
			}
			codes[code] = true
		}
	}
	for id, profile := range p.Profiles {
		if !SafeID(id) || id == "M0" || len(profile.Tests) == 0 {
			return errors.New("profiles require safe IDs and explicit nonempty tests")
		}
		seen := map[string]bool{}
		for _, test := range profile.Tests {
			if !tests[test] || seen[test] {
				return fmt.Errorf("profile %s: unknown or duplicate test %s", id, test)
			}
			seen[test] = true
		}
		for _, command := range profile.Build {
			if !commandOK(command) {
				return fmt.Errorf("profile %s: invalid build command", id)
			}
		}
		effective := EffectiveMutationProfile(p, id)
		if err := validateMutationResources(effective.Resources, effective.Env); err != nil {
			return fmt.Errorf("profile %s: %w", id, err)
		}
		if cache := profile.Cache; cache != nil {
			if !cache.Hermetic || len(cache.Inputs) == 0 || len(cache.Outputs) == 0 ||
				len(cache.Tools) == 0 || len(effective.Build) == 0 {
				return fmt.Errorf("profile %s: cache requires hermetic=true, inputs, outputs, tools and build", id)
			}
			paths := map[string]bool{}
			for _, name := range append(append([]string{}, cache.Inputs...), cache.Outputs...) {
				if !MutationRelativePath(name) || paths[name] {
					return fmt.Errorf("profile %s: unsafe or duplicate cache path %s", id, name)
				}
				paths[name] = true
			}
			for _, tool := range cache.Tools {
				if tool == "" || strings.ContainsRune(tool, 0) {
					return fmt.Errorf("profile %s: invalid cache tool", id)
				}
			}
		}
	}
	known := map[string]bool{}
	for _, m := range p.Mutants {
		if !SafeID(m.ID) || m.ID == "M0" || known[m.ID] || len(m.Edits) == 0 {
			return errors.New("mutants require unique safe IDs other than M0 and nonempty edits")
		}
		known[m.ID] = true
		if m.Profile != "" {
			if _, ok := p.Profiles[m.Profile]; !ok {
				return fmt.Errorf("%s: unknown profile %s", m.ID, m.Profile)
			}
		}
		for _, edit := range m.Edits {
			if !MutationRelativePath(edit.Path) || edit.Before == "" || edit.Before == edit.After {
				return fmt.Errorf("%s: unsafe, empty or no-op edit", m.ID)
			}
		}
		seenTests := map[string]bool{}
		for _, id := range m.Tests {
			if !tests[id] || seenTests[id] {
				return fmt.Errorf("%s: unknown or duplicate test %s", m.ID, id)
			}
			if m.Profile != "" && !containsMutationTest(p.Profiles[m.Profile].Tests, id) {
				return fmt.Errorf("%s: test %s is outside profile", m.ID, id)
			}
			seenTests[id] = true
		}
		priority := map[string]bool{}
		for _, id := range m.PriorityTests {
			if !tests[id] || priority[id] ||
				(len(m.Tests) > 0 && !seenTests[id]) ||
				(m.Profile != "" && !containsMutationTest(p.Profiles[m.Profile].Tests, id)) {
				return fmt.Errorf("%s: priority test %s is duplicate or outside selection", m.ID, id)
			}
			priority[id] = true
		}
	}
	if len(selected) == 0 {
		return errors.New("explicit nonempty mutant selection is required; no implicit full run")
	}
	seen := map[string]bool{}
	for _, id := range selected {
		if !known[id] || seen[id] {
			return fmt.Errorf("unknown or duplicate mutant: %q", id)
		}
		seen[id] = true
	}
	if err := validateMutationResources(p.Resources, p.Env); err != nil {
		return err
	}
	if err := validateMutationResources(MutationControlResources(p, selected), p.Env); err != nil {
		return fmt.Errorf("control run resources: %w", err)
	}
	return nil
}

func validateMutationResources(r MutationResources, env map[string]string) error {
	return ValidateJob(Job{Version: 1, ID: "mutation-check", Profile: "mutation-v1",
		Command: []string{"/usr/bin/true"}, Dir: "/",
		Cores: r.Cores, Threads: r.Threads, MemoryMiB: r.MemoryMiB,
		Pids: r.Pids, TimeoutSec: r.TimeoutSec, Env: env})
}

// ApplyMutation требует ровно один якорь в исходном файле.
func ApplyMutation(original string, edit MutationEdit) (string, error) {
	if edit.Before == "" || edit.Before == edit.After || strings.Count(original, edit.Before) != 1 {
		return "", errors.New("anchor must occur exactly once and replacement must not be a no-op")
	}
	return strings.Replace(original, edit.Before, edit.After, 1), nil
}

func FindMutation(p MutationPlan, id string) (Mutation, bool) {
	for _, m := range p.Mutants {
		if m.ID == id {
			return m, true
		}
	}
	return Mutation{}, false
}
