package domain

import (
	"bytes"
	"errors"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var safeID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,95}$`)

func SafeID(s string) bool { return safeID.MatchString(s) }

func ValidToolAlias(s string) bool {
	return strings.HasPrefix(s, "@") && SafeID(strings.TrimPrefix(s, "@"))
}

func Within(parent, child string) bool {
	r, err := filepath.Rel(parent, child)
	return err == nil && r != ".." && !filepath.IsAbs(r) &&
		(len(r) < 3 || r[:3] != ".."+string(filepath.Separator))
}

func ValidateJob(j Job) error {
	if j.Version != 1 || !SafeID(j.ID) || !SafeID(j.Profile) {
		return errors.New("version must be 1; id and profile must be safe identifiers")
	}
	if (j.Batch != "" && !SafeID(j.Batch)) || (j.TestID != "" && !SafeID(j.TestID)) {
		return errors.New("invalid batch or test_id")
	}
	if j.Threads < 0 || j.Threads > 65536 || (j.WorkspaceMode != "" && j.WorkspaceMode != "exclusive" && j.WorkspaceMode != "shared") {
		return errors.New("invalid threads or workspace_mode (exclusive/shared)")
	}
	if len(j.Command) == 0 || j.Command[0] == "" ||
		(!filepath.IsAbs(j.Command[0]) && !ValidToolAlias(j.Command[0])) ||
		!filepath.IsAbs(j.Dir) || j.Cores < 1 || j.MemoryMiB < 16 || j.MemoryMiB > 1<<40 ||
		j.Pids < 1 || j.Pids > 1<<22 || j.TimeoutSec < 1 || j.TimeoutSec > 365*86400 ||
		j.Priority < -1000 || j.Priority > 1000 {
		return errors.New("invalid command, dir, CPU, memory, pids, timeout or priority")
	}
	for _, s := range j.Command {
		if bytes.IndexByte([]byte(s), 0) >= 0 {
			return errors.New("command contains NUL")
		}
	}
	seen := map[string]bool{}
	for _, id := range j.DependsOn {
		if !SafeID(id) || id == j.ID || seen[id] {
			return errors.New("invalid, duplicate or self dependency")
		}
		seen[id] = true
	}
	seen = map[string]bool{}
	for _, name := range j.Locks {
		if !SafeID(name) || seen[name] {
			return errors.New("invalid or duplicate lock")
		}
		seen[name] = true
	}
	for k, v := range j.Env {
		if k == "" || bytes.ContainsAny([]byte(k), "=\x00") || bytes.IndexByte([]byte(v), 0) >= 0 {
			return errors.New("invalid environment")
		}
	}
	if j.ResultFile != "" && (filepath.IsAbs(j.ResultFile) || !Within(j.Dir, filepath.Join(j.Dir, j.ResultFile))) {
		return errors.New("result_file must be a relative path inside dir")
	}
	return nil
}

func terminal(status string) bool { return status != "queued" && status != "running" }
func Terminal(status string) bool { return terminal(status) }

func (s *State) Ordered() []*Entry {
	out := make([]*Entry, 0, len(s.Entries))
	for _, e := range s.Entries {
		out = append(out, e)
	}
	sortEntries(out)
	return out
}

func sortEntries(out []*Entry) {
	now := time.Now()
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		// Время ожидания повышает приоритет и предотвращает голодание.
		pa := a.Job.Priority + int(now.Sub(a.Submitted)/time.Minute)
		pb := b.Job.Priority + int(now.Sub(b.Submitted)/time.Minute)
		if pa != pb {
			return pa > pb
		}
		if !a.Submitted.Equal(b.Submitted) {
			return a.Submitted.Before(b.Submitted)
		}
		return a.Job.ID < b.Job.ID
	})
}

func (s *State) DependencyReason(e *Entry) (string, bool) {
	for _, id := range e.Job.DependsOn {
		dep, exists := s.Entries[id]
		if !exists {
			return "missing dependency: " + id, false
		}
		if terminal(dep.Status) && dep.Status != "succeeded" {
			return "unsuccessful dependency: " + id, true
		}
		if dep.Status != "succeeded" {
			return "waiting for dependency: " + id, false
		}
	}
	return "", false
}

func (s *State) Cycle(id string, visiting, done map[string]bool) bool {
	if visiting[id] {
		return true
	}
	if done[id] {
		return false
	}
	e := s.Entries[id]
	if e == nil || e.Status != "queued" {
		return false
	}
	visiting[id] = true
	for _, dep := range e.Job.DependsOn {
		if s.Cycle(dep, visiting, done) {
			return true
		}
	}
	delete(visiting, id)
	done[id] = true
	return false
}
