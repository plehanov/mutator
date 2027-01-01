//go:build linux

package infrastructure

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/plehanov/mutator/internal/domain"
)

type MutationCandidate struct {
	ID       string                     `json:"id"`
	Profile  string                     `json:"profile,omitempty"`
	Tests    []string                   `json:"tests"`
	Paths    []string                   `json:"paths"`
	Coverage *MutationCandidateCoverage `json:"coverage,omitempty"`
}

type MutationProposal struct {
	Version         int                 `json:"version"`
	Source          string              `json:"source"`
	BaseCommit      string              `json:"base_commit,omitempty"`
	Method          string              `json:"method"`
	Changed         []string            `json:"changed"`
	Deleted         []string            `json:"deleted"`
	Conflicts       []string            `json:"conflicts"`
	Unmatched       []string            `json:"unmatched"`
	Selected        []string            `json:"selected"`
	Candidates      []MutationCandidate `json:"candidates"`
	Ready           bool                `json:"ready"`
	ValidationError string              `json:"validation_error,omitempty"`
}

func resolveMutationSource(plan, source string) (string, error) {
	if source == "" {
		return "", errors.New("mutation plan requires a source directory")
	}
	if !filepath.IsAbs(source) {
		source = filepath.Join(filepath.Dir(plan), source)
	}
	resolved, err := filepath.EvalSymlinks(source)
	if err != nil {
		return "", err
	}
	return filepath.Abs(resolved)
}

// ProposeMutation selects by file intersection and never starts tasks.
func ProposeMutation(planPath, base, coverage string, paths []string, c Config) (MutationProposal, error) {
	result := MutationProposal{
		Version: 1, Method: "changed_files", Changed: []string{}, Deleted: []string{}, Conflicts: []string{},
		Unmatched: []string{}, Selected: []string{}, Candidates: []MutationCandidate{},
	}
	if base != "" && len(paths) != 0 {
		return result, errors.New("--base and --changed are mutually exclusive")
	}
	var plan domain.MutationPlan
	if err := decodeFile(planPath, &plan); err != nil {
		return result, err
	}
	if plan.Version != 1 {
		return result, errors.New("unsupported mutation plan version")
	}
	source, err := resolveMutationSource(planPath, plan.Source)
	if err != nil {
		return result, err
	}
	result.Source = source
	changed := map[string]bool{}
	if len(paths) == 0 {
		if base == "" {
			base = "HEAD"
		}
		result.BaseCommit, changed, result.Deleted, result.Conflicts, err = gitMutationChanges(source, base)
		if err != nil {
			return result, err
		}
		result.Method = "git_diff"
	} else {
		root, err := os.OpenRoot(source)
		if err != nil {
			return result, err
		}
		defer root.Close()
		for _, path := range paths {
			changed[path] = true
			if domain.MutationRelativePath(path) {
				if _, err := root.Lstat(path); os.IsNotExist(err) {
					result.Deleted = append(result.Deleted, path)
				} else if err != nil {
					return result, err
				}
			}
		}
		sort.Strings(result.Deleted)
		result.Deleted = slices.Compact(result.Deleted)
	}
	for path := range changed {
		if !domain.MutationRelativePath(path) || !utf8.ValidString(path) {
			return result, fmt.Errorf("unsafe changed path: %q", path)
		}
		result.Changed = append(result.Changed, path)
	}
	sort.Strings(result.Changed)
	done := map[string]bool{}
	for _, mutant := range plan.Mutants {
		var overlap []string
		for _, edit := range mutant.Edits {
			if changed[edit.Path] && !slices.Contains(overlap, edit.Path) {
				overlap = append(overlap, edit.Path)
				done[edit.Path] = true
			}
		}
		if len(overlap) == 0 {
			continue
		}
		sort.Strings(overlap)
		candidate := mutationCoverageCandidate(plan, mutant)
		candidate.Paths = overlap
		result.Candidates = append(result.Candidates, candidate)
		result.Selected = append(result.Selected, mutant.ID)
	}
	for _, path := range result.Changed {
		if !done[path] {
			result.Unmatched = append(result.Unmatched, path)
		}
	}
	if len(result.Selected) == 0 || len(result.Conflicts) > 0 {
		return result, nil
	}
	resolved, err := resolveMutationPlan(planPath, plan, result.Selected, c)
	if err == nil && domain.MutationControlResources(resolved, result.Selected).MemoryMiB > c.MemoryMiB {
		err = errors.New("mutation task memory exceeds pool budget")
	}
	if err == nil {
		_, err = ValidateMutationInputs(resolved, result.Selected)
	}
	if err != nil {
		result.ValidationError = err.Error()
		return result, nil
	}
	if coverage != "" {
		if err := addMutationCoverage(coverage, source, resolved, result.Candidates); err != nil {
			return result, err
		}
	}
	result.Ready = len(result.Unmatched) == 0 && len(result.Deleted) == 0
	return result, nil
}

func gitMutationChanges(source, base string) (string, map[string]bool, []string, []string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	run := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"-c", "core.fsmonitor=false"}, args...)...)
		cmd.Dir = source
		for _, entry := range os.Environ() {
			key, _, _ := strings.Cut(entry, "=")
			switch key {
			case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX", "GIT_OPTIONAL_LOCKS":
				continue
			}
			cmd.Env = append(cmd.Env, entry)
		}
		cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0")
		var output, diagnostic boundedToolOutput
		cmd.Stdout, cmd.Stderr = &output, &diagnostic
		err := cmd.Run()
		if err != nil {
			if diagnostic.data.Len() != 0 {
				message := diagnostic.data.Bytes()
				return nil, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(message[:min(len(message), 4096)])))
			}
			return nil, fmt.Errorf("git %s: %w", args[0], err)
		}
		return output.data.Bytes(), nil
	}
	var deleted, conflicts = []string{}, []string{}
	raw, err := run("rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil {
		return "", nil, deleted, conflicts, err
	}
	commit := strings.TrimSpace(string(raw))
	// With rename detection disabled each status is followed by exactly one path.
	raw, err = run("diff", "--relative", "--name-status", "-z", "--no-renames", "--no-ext-diff", "--no-textconv", commit, "--", ".")
	if err != nil {
		return "", nil, deleted, conflicts, err
	}
	changed := map[string]bool{}
	fields := splitGitPaths(raw)
	if len(fields)%2 != 0 {
		return "", nil, deleted, conflicts, errors.New("invalid git name-status output")
	}
	for i := 0; i < len(fields); i += 2 {
		path := fields[i+1]
		changed[path] = true
		if fields[i] == "D" {
			deleted = append(deleted, path)
		}
	}
	raw, err = run("ls-files", "--others", "--exclude-standard", "-z", "--", ".")
	if err != nil {
		return "", nil, deleted, conflicts, err
	}
	for _, path := range splitGitPaths(raw) {
		changed[path] = true
	}
	raw, err = run("diff", "--relative", "--name-only", "--diff-filter=U", "-z", "--no-ext-diff", "--no-textconv", "--", ".")
	if err != nil {
		return "", nil, deleted, conflicts, err
	}
	conflicts = append(conflicts, splitGitPaths(raw)...)
	for _, path := range conflicts {
		changed[path] = true
	}
	sort.Strings(deleted)
	sort.Strings(conflicts)
	return commit, changed, deleted, conflicts, nil
}

type boundedToolOutput struct{ data bytes.Buffer }

func (b *boundedToolOutput) Write(p []byte) (int, error) {
	const limit = 16 * 1024 * 1024
	if len(p) > limit-b.data.Len() {
		return 0, errors.New("tool output exceeds 16 MiB; provide a smaller selection")
	}
	return b.data.Write(p)
}

func splitGitPaths(b []byte) []string {
	if len(b) == 0 {
		return nil
	}
	fields := bytes.Split(bytes.TrimSuffix(b, []byte{0}), []byte{0})
	paths := make([]string, 0, len(fields))
	for _, field := range fields {
		paths = append(paths, string(field))
	}
	return paths
}
