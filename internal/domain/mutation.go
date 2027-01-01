package domain

import (
	"errors"
	"fmt"
	"path"
	"strings"
)

// MutationPlan описывает клиентский способ сборки и проверки, а не язык проекта.
type MutationPlan struct {
	Version        int               `json:"version"`
	Source         string            `json:"source"`
	Include        []string          `json:"include"`
	Exclude        []string          `json:"exclude,omitempty"`
	MaxSnapshotMiB int64             `json:"max_snapshot_mib,omitempty"`
	Build          [][]string        `json:"build,omitempty"`
	Tests          []MutationTest    `json:"tests"`
	Mutants        []Mutation        `json:"mutants"`
	Resources      MutationResources `json:"resources"`
	Env            map[string]string `json:"env,omitempty"`
}

type MutationResources struct {
	Cores      int   `json:"cores"`
	Threads    int   `json:"threads"`
	MemoryMiB  int64 `json:"memory_mib"`
	Pids       int   `json:"pids"`
	TimeoutSec int   `json:"timeout_sec"`
}

type MutationTest struct {
	ID            string   `json:"id"`
	Command       []string `json:"command"`
	KillExitCodes []int    `json:"kill_exit_codes"`
}

type Mutation struct {
	ID         string         `json:"id"`
	Edits      []MutationEdit `json:"edits"`
	Tests      []string       `json:"tests,omitempty"`
	Equivalent bool           `json:"equivalent,omitempty"`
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
	tests := map[string]bool{}
	for _, t := range p.Tests {
		if !SafeID(t.ID) || tests[t.ID] || !commandOK(t.Command) || len(t.KillExitCodes) == 0 {
			return errors.New("tests require unique safe IDs, commands and explicit kill_exit_codes")
		}
		tests[t.ID] = true
		for _, code := range t.KillExitCodes {
			// Коды сигналов и типовые ошибки shell не доказывают провал проверки.
			if code < 1 || code > 125 {
				return errors.New("kill_exit_codes must be in 1..125")
			}
		}
	}
	known := map[string]bool{}
	for _, m := range p.Mutants {
		if !SafeID(m.ID) || m.ID == "M0" || known[m.ID] || len(m.Edits) == 0 {
			return errors.New("mutants require unique safe IDs other than M0 and nonempty edits")
		}
		known[m.ID] = true
		files := map[string]bool{}
		for _, edit := range m.Edits {
			if !MutationRelativePath(edit.Path) || edit.Before == "" || edit.Before == edit.After || files[edit.Path] {
				return fmt.Errorf("%s: unsafe, duplicate-file, empty or no-op edit", m.ID)
			}
			files[edit.Path] = true
		}
		seenTests := map[string]bool{}
		for _, id := range m.Tests {
			if !tests[id] || seenTests[id] {
				return fmt.Errorf("%s: unknown or duplicate test %s", m.ID, id)
			}
			seenTests[id] = true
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
	r := p.Resources
	return ValidateJob(Job{Version: 1, ID: "mutation-check", Profile: "mutation-v1",
		Command: []string{"/usr/bin/true"}, Dir: "/",
		Cores: r.Cores, Threads: r.Threads, MemoryMiB: r.MemoryMiB,
		Pids: r.Pids, TimeoutSec: r.TimeoutSec, Env: p.Env})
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
