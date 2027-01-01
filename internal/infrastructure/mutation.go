//go:build linux

package infrastructure

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/plehanov/mutator/internal/domain"
)

type MutationFile struct {
	Path string      `json:"path"`
	Hash string      `json:"sha256"`
	Mode fs.FileMode `json:"mode"`
}

type PreparedMutation struct {
	Version     int                 `json:"version"`
	Batch       string              `json:"batch"`
	Fingerprint string              `json:"input_fingerprint"`
	Plan        domain.MutationPlan `json:"plan"`
	Selected    []string            `json:"selected"`
	Files       []MutationFile      `json:"files"`
}

type MutationResult struct {
	ID       string   `json:"id"`
	Status   string   `json:"status"`
	Test     string   `json:"test,omitempty"`
	ExitCode int      `json:"exit_code"`
	Reason   string   `json:"reason,omitempty"`
	TestsRun []string `json:"tests_run,omitempty"`
}

func mutationHash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// mutationRead не следует по ссылкам даже внутри разрешённого дерева.
func mutationRead(root, relative string) ([]byte, fs.FileMode, error) {
	if !domain.MutationRelativePath(relative) {
		return nil, 0, errors.New("unsafe mutation file path")
	}
	current := root
	parts := strings.Split(relative, "/")
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return nil, 0, err
		}
		if info.Mode()&os.ModeSymlink != 0 || (i < len(parts)-1 && !info.IsDir()) {
			return nil, 0, fmt.Errorf("symlink or non-directory component: %s", relative)
		}
		if i == len(parts)-1 {
			if !info.Mode().IsRegular() {
				return nil, 0, fmt.Errorf("not a regular file: %s", relative)
			}
			// Ограничение отдельного файла не даёт прочитать случайный гигабайтный индекс.
			if info.Size() > 64*domain.MiB {
				return nil, 0, fmt.Errorf("mutation file exceeds 64 MiB: %s", relative)
			}
			b, err := os.ReadFile(current)
			return b, info.Mode().Perm(), err
		}
	}
	return nil, 0, errors.New("empty mutation path")
}

func mutationWrite(path string, b []byte, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(b)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

func mutationExcluded(relative string, excludes []string) bool {
	for _, part := range strings.Split(relative, "/") {
		if part == ".git" || part == ".opencode" || part == ".mutator" || part == "__pycache__" {
			return true
		}
	}
	for _, excluded := range excludes {
		if relative == excluded || strings.HasPrefix(relative, excluded+"/") {
			return true
		}
	}
	return false
}

// LoadMutationPlan разрешает только команды и пути; пользовательский код не запускается.
func LoadMutationPlan(path string, selected []string, c Config) (domain.MutationPlan, error) {
	var p domain.MutationPlan
	if err := decodeFile(path, &p); err != nil {
		return p, err
	}
	if err := domain.ValidateMutationPlan(p, selected); err != nil {
		return p, err
	}
	if !filepath.IsAbs(p.Source) {
		p.Source = filepath.Join(filepath.Dir(path), p.Source)
	}
	source, err := filepath.EvalSymlinks(p.Source)
	if err != nil {
		return p, err
	}
	p.Source, err = filepath.Abs(source)
	if err != nil {
		return p, err
	}
	r := p.Resources
	resolve := func(command []string) ([]string, error) {
		j := Job{Version: 1, ID: "mutation-check", Profile: "mutation-v1",
			Command: command, Dir: p.Source, Cores: r.Cores, Threads: r.Threads,
			MemoryMiB: r.MemoryMiB, Pids: r.Pids, TimeoutSec: r.TimeoutSec, Env: p.Env}
		resolved, _, err := resolveTools(c, j, "", nil)
		return resolved, err
	}
	for i := range p.Build {
		p.Build[i], err = resolve(p.Build[i])
		if err != nil {
			return p, err
		}
	}
	for i := range p.Tests {
		p.Tests[i].Command, err = resolve(p.Tests[i].Command)
		if err != nil {
			return p, err
		}
	}
	return p, nil
}

func mutationCollect(p domain.MutationPlan) ([]MutationFile, error) {
	paths := map[string]bool{}
	for _, include := range p.Include {
		// Проверка родителей до WalkDir исключает выход через включённую ссылку.
		current := p.Source
		for _, part := range strings.Split(include, "/") {
			current = filepath.Join(current, part)
			info, err := os.Lstat(current)
			if err != nil {
				return nil, err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("symlink include: %s", include)
			}
		}
		err := filepath.WalkDir(current, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(p.Source, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if mutationExcluded(rel, p.Exclude) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("snapshot does not accept symlinks: %s", rel)
			}
			if !d.IsDir() {
				paths[rel] = true
				if len(paths) > 20000 {
					return errors.New("snapshot exceeds 20000 files; narrow include")
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if len(paths) == 0 {
		return nil, errors.New("snapshot selection is empty")
	}
	limit := p.MaxSnapshotMiB
	if limit == 0 {
		limit = 256
	}
	var total int64
	files := make([]MutationFile, 0, len(paths))
	for relative := range paths {
		b, mode, err := mutationRead(p.Source, relative)
		if err != nil {
			return nil, err
		}
		total += int64(len(b))
		if total > limit*domain.MiB {
			return nil, errors.New("snapshot exceeds max_snapshot_mib; narrow include")
		}
		files = append(files, MutationFile{Path: relative, Hash: mutationHash(b), Mode: mode})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

func mutationAnchors(p domain.MutationPlan, selected []string, files []MutationFile) error {
	included := map[string]bool{}
	for _, f := range files {
		included[f.Path] = true
	}
	for _, id := range selected {
		m, _ := domain.FindMutation(p, id)
		for _, edit := range m.Edits {
			if !included[edit.Path] {
				return fmt.Errorf("%s: edited file is not included: %s", id, edit.Path)
			}
			b, _, err := mutationRead(p.Source, edit.Path)
			if err != nil {
				return err
			}
			if _, err := domain.ApplyMutation(string(b), edit); err != nil {
				return fmt.Errorf("%s %s: %w", id, edit.Path, err)
			}
		}
	}
	return nil
}

func ValidateMutationInputs(p domain.MutationPlan, selected []string) (int, error) {
	files, err := mutationCollect(p)
	if err != nil {
		return 0, err
	}
	return len(files), mutationAnchors(p, selected, files)
}

// PrepareMutation публикует новый снимок. Существующий прогон никогда не перезаписывается.
func PrepareMutation(p domain.MutationPlan, selected []string, destination, batch string) (PreparedMutation, error) {
	prepared := PreparedMutation{Version: 1, Batch: batch, Plan: p, Selected: selected}
	if err := domain.ValidateMutationPlan(p, selected); err != nil {
		return prepared, err
	}
	if !domain.SafeID(batch) {
		return prepared, errors.New("invalid mutation batch")
	}
	if domain.Within(p.Source, destination) {
		// Только исключённый .mutator безопасен для снимка внутри исходного проекта.
		rel, _ := filepath.Rel(p.Source, destination)
		if !mutationExcluded(filepath.ToSlash(rel), p.Exclude) {
			return prepared, errors.New("run directory inside source must be excluded from snapshot")
		}
	}
	files, err := mutationCollect(p)
	if err != nil {
		return prepared, err
	}
	if err := mutationAnchors(p, selected, files); err != nil {
		return prepared, err
	}
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		return prepared, errors.New("mutation run directory already exists or cannot be inspected")
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return prepared, err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(destination), ".mutation-prepare-")
	if err != nil {
		return prepared, err
	}
	defer os.RemoveAll(tmp)
	for _, f := range files {
		b, _, err := mutationRead(p.Source, f.Path)
		if err != nil {
			return prepared, err
		}
		if mutationHash(b) != f.Hash {
			return prepared, errors.New("source changed during snapshot preparation")
		}
		if err := mutationWrite(filepath.Join(tmp, "snapshot", f.Path), b, f.Mode); err != nil {
			return prepared, err
		}
	}
	// Проверяется и состав, и содержимое: новый или удалённый файл меняет входы.
	again, err := mutationCollect(p)
	if err != nil {
		return prepared, err
	}
	a, _ := json.Marshal(files)
	b, _ := json.Marshal(again)
	if string(a) != string(b) {
		return prepared, errors.New("source changed during snapshot preparation")
	}
	prepared.Files = files
	fingerprint, err := mutationFingerprint(p, files)
	if err != nil {
		return prepared, err
	}
	prepared.Fingerprint = fingerprint
	if err := atomicJSON(filepath.Join(tmp, "prepared.json"), prepared); err != nil {
		return prepared, err
	}
	for _, id := range append([]string{"M0"}, selected...) {
		if err := os.MkdirAll(filepath.Join(tmp, "tasks", id), 0700); err != nil {
			return prepared, err
		}
	}
	// Mkdir служит эксклюзивной публикацией; rename не заменяет чужой каталог.
	if err := os.Mkdir(destination, 0700); err != nil {
		return prepared, err
	}
	for _, name := range []string{"snapshot", "prepared.json", "tasks"} {
		if err := os.Rename(filepath.Join(tmp, name), filepath.Join(destination, name)); err != nil {
			return prepared, err
		}
	}
	return prepared, nil
}

func ReadPreparedMutation(run string) (PreparedMutation, error) {
	var p PreparedMutation
	err := decodeFile(filepath.Join(run, "prepared.json"), &p)
	if err != nil {
		return p, err
	}
	if p.Version != 1 || !domain.SafeID(p.Batch) || len(p.Files) == 0 {
		return p, errors.New("invalid prepared mutation")
	}
	fingerprint, err := mutationFingerprint(p.Plan, p.Files)
	if err != nil || fingerprint != p.Fingerprint {
		return p, errors.New("prepared mutation fingerprint mismatch")
	}
	return p, domain.ValidateMutationPlan(p.Plan, p.Selected)
}

func mutationFingerprint(plan domain.MutationPlan, files []MutationFile) (string, error) {
	b, err := json.Marshal(struct {
		Plan  domain.MutationPlan `json:"plan"`
		Files []MutationFile      `json:"files"`
	}{plan, files})
	if err != nil {
		return "", err
	}
	return mutationHash(b), nil
}

// ExecuteMutation выполняется только как обычная задача ресурсного планировщика.
func ExecuteMutation(run, id string, out io.Writer) (MutationResult, error) {
	result := MutationResult{ID: id, Status: "infrastructure_error", ExitCode: -1}
	prepared, err := ReadPreparedMutation(run)
	if err != nil {
		return result, err
	}
	var mutant domain.Mutation
	if id != "M0" {
		selected := false
		for _, s := range prepared.Selected {
			selected = selected || s == id
		}
		if !selected {
			return result, errors.New("worker ID is not in prepared selection")
		}
		mutant, _ = domain.FindMutation(prepared.Plan, id)
		var control MutationResult
		if err := decodeFile(filepath.Join(run, "results", "M0.json"), &control); err != nil || control.Status != "baseline_clean" {
			return result, errors.New("successful M0 is required before mutant execution")
		}
	}
	source := filepath.Join(run, "tasks", id, "source")
	if err := os.Mkdir(source, 0700); err != nil {
		return result, err
	}
	// Копируются только файлы манифеста: артефакты соседней задачи не являются входами.
	seen := map[string]bool{}
	for _, f := range prepared.Files {
		if seen[f.Path] || !domain.MutationRelativePath(f.Path) {
			return result, errors.New("invalid or duplicate snapshot path")
		}
		seen[f.Path] = true
		b, _, err := mutationRead(filepath.Join(run, "snapshot"), f.Path)
		if err != nil {
			return result, err
		}
		if mutationHash(b) != f.Hash {
			return result, fmt.Errorf("snapshot hash mismatch: %s", f.Path)
		}
		if err := mutationWrite(filepath.Join(source, f.Path), b, f.Mode.Perm()); err != nil {
			return result, err
		}
	}
	for _, edit := range mutant.Edits {
		b, mode, err := mutationRead(source, edit.Path)
		if err != nil {
			return result, err
		}
		changed, err := domain.ApplyMutation(string(b), edit)
		if err != nil {
			return result, err
		}
		path := filepath.Join(source, edit.Path)
		// Только отдельная рабочая копия становится доступной для замены.
		if err := os.Chmod(path, mode|0200); err != nil {
			return result, err
		}
		if err := os.WriteFile(path, []byte(changed), mode|0200); err != nil {
			return result, err
		}
	}
	execute := func(command []string) (int, error) {
		fmt.Fprintf(out, "COMMAND %q\n", command)
		cmd := exec.Command(command[0], command[1:]...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = source, out, out
		for _, value := range os.Environ() {
			// Результат адаптера записывает только движок, не дочерний тест.
			if !strings.HasPrefix(value, "MUTATOR_RESULT_FILE=") {
				cmd.Env = append(cmd.Env, value)
			}
		}
		if err := cmd.Run(); err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return exit.ExitCode(), nil
			}
			return -1, err
		}
		return 0, nil
	}
	for _, command := range prepared.Plan.Build {
		code, err := execute(command)
		if err != nil || code != 0 {
			result.Status, result.ExitCode = "build_error", code
			if err != nil {
				result.Status, result.Reason = "infrastructure_error", err.Error()
			}
			return result, nil
		}
	}
	for _, test := range prepared.Plan.Tests {
		if id != "M0" && len(mutant.Tests) > 0 {
			matches := false
			for _, s := range mutant.Tests {
				matches = matches || s == test.ID
			}
			if !matches {
				continue
			}
		}
		code, err := execute(test.Command)
		result.TestsRun = append(result.TestsRun, test.ID)
		result.ExitCode, result.Test = code, test.ID
		if err != nil {
			result.Reason = err.Error()
			return result, nil
		}
		if code == 0 {
			continue
		}
		if id == "M0" {
			result.Status = "control_failed"
			return result, nil
		}
		for _, allowed := range test.KillExitCodes {
			if code == allowed {
				result.Status = "killed"
				return result, nil
			}
		}
		result.Status = "test_error"
		return result, nil
	}
	result.Test, result.ExitCode = "", 0
	switch {
	case id == "M0":
		result.Status = "baseline_clean"
	case mutant.Equivalent:
		result.Status = "equivalent"
	default:
		result.Status = "survived"
	}
	return result, nil
}

func SaveMutationResult(run string, result MutationResult) error {
	if !domain.SafeID(result.ID) {
		return errors.New("invalid mutation result ID")
	}
	b, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	return mutationWrite(filepath.Join(run, "results", result.ID+".json"), append(b, '\n'), 0600)
}

func ReadMutationResult(run, id string) (MutationResult, error) {
	var r MutationResult
	if !domain.SafeID(id) {
		return r, errors.New("invalid mutation result ID")
	}
	err := decodeFile(filepath.Join(run, "results", id+".json"), &r)
	if err == nil && r.ID != id {
		err = errors.New("mutation result ID mismatch")
	}
	return r, err
}

func MutationSucceeded(status string) bool {
	return status == "baseline_clean" || status == "killed" || status == "equivalent"
}

func MutationBatchID() string {
	return fmt.Sprintf("mutation-%d", time.Now().UnixNano())
}
