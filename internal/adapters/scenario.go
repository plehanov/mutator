package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"time"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

type Scenario struct {
	Version        int       `json:"version"`
	Batch          string    `json:"batch,omitempty"`
	Catalog        string    `json:"catalog,omitempty"`
	Tools          string    `json:"tools,omitempty"`
	Heuristics     string    `json:"heuristics,omitempty"`
	Selection      Selection `json:"selection"`
	WaitTimeoutSec int       `json:"wait_timeout_sec"`
}

type FailureSummary struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Reason string `json:"reason"`
	Log    string `json:"log"`
}

type ScenarioSummary struct {
	Version        int               `json:"version"`
	Batch          string            `json:"batch"`
	Finished       bool              `json:"finished"`
	Success        bool              `json:"success"`
	ElapsedSec     float64           `json:"elapsed_sec"`
	Statuses       map[string]int    `json:"statuses"`
	Counts         map[string]int64  `json:"counts"`
	Failures       []FailureSummary  `json:"failures"`
	ArtifactsDir   string            `json:"artifacts_dir"`
	Logs           map[string]string `json:"logs"`
	ReportJSON     string            `json:"report_json"`
	ReportMarkdown string            `json:"report_markdown"`
	Heuristics     string            `json:"heuristics"`
	Note           string            `json:"note,omitempty"`
}

type CommandError struct {
	Code    int
	Message string
}

func (e *CommandError) Error() string { return e.Message }
func ExitCode(err error) int {
	var e *CommandError
	if errors.As(err, &e) {
		return e.Code
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	return 2
}

func loadScenario(workspace, path string) (Scenario, error) {
	var s Scenario
	if err := decodeFile(path, &s); err != nil {
		return s, err
	}
	if s.Version != 1 || s.WaitTimeoutSec < 1 || s.WaitTimeoutSec > 7*86400 {
		return s, errors.New("scenario requires version=1 and wait_timeout_sec=1..604800")
	}
	if s.Batch == "" {
		s.Batch = fmt.Sprintf("scenario-%d", time.Now().UnixNano())
	}
	if !domain.SafeID(s.Batch) {
		return s, errors.New("invalid scenario batch")
	}
	base, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return s, err
	}
	for _, ref := range []*string{&s.Catalog, &s.Tools, &s.Heuristics} {
		if *ref != "" && !filepath.IsAbs(*ref) {
			*ref = filepath.Join(base, *ref)
		}
	}
	if s.Catalog == "" {
		s.Catalog = filepath.Join(workspace, "configs", "catalog.json")
	}
	if s.Heuristics != "" {
		var h domain.Heuristics
		if err := decodeFile(s.Heuristics, &h); err != nil {
			return s, err
		}
		if err := domain.ValidateHeuristics(&h, time.Now()); err != nil {
			return s, err
		}
	}
	return s, nil
}

func publishSame(path string, v any) error {
	if err := publishJSON(path, v); err != nil {
		if !os.IsExist(err) {
			return err
		}
		old, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		current, _ := json.Marshal(v)
		var a, b any
		if json.Unmarshal(old, &a) != nil || json.Unmarshal(current, &b) != nil || !reflect.DeepEqual(a, b) {
			return errors.New("scenario ID is already bound to different inputs: " + path)
		}
	}
	return nil
}

func scenario(ctx context.Context, workspace, path string, detach, asJSON bool, out io.Writer) error {
	s, err := loadScenario(workspace, path)
	if err != nil {
		return err
	}
	c, err := loadConfig(filepath.Join(workspace, "configs", "host.json"))
	if err != nil {
		return err
	}
	dir := filepath.Join(c.StateDir, "scenarios", s.Batch)
	snapshot := filepath.Join(dir, "scenario.json")
	if err := publishSame(snapshot, s); err != nil {
		return err
	}
	if detach {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		f, err := os.OpenFile(filepath.Join(dir, "monitor.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer f.Close()
		cmd := exec.Command(exe, "scenario", "--workspace", workspace, "--scenario", snapshot, "--json")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Stdout, cmd.Stderr = f, f
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return json.NewEncoder(out).Encode(map[string]any{"batch": s.Batch, "monitor_pid": cmd.Process.Pid, "summary": filepath.Join(dir, "summary.json"), "state": "starting"})
	}
	lease, err := (infrastructure.Backend{}).AcquireLock(filepath.Join(dir, "monitor.lock"))
	if err != nil {
		return err
	}
	defer lease.Close()
	selection := filepath.Join(dir, "selection.json")
	if err := publishSame(selection, s.Selection); err != nil {
		return err
	}
	argv := []string{"validate", "--workspace", workspace, "--selection", selection, "--catalog", s.Catalog, "--batch", s.Batch}
	if s.Tools != "" {
		argv = append(argv, "--tools", s.Tools)
	}
	var resolved bytes.Buffer
	if err := CLI(argv, &resolved); err != nil {
		return err
	}
	var manifest BatchManifest
	if err := json.Unmarshal(resolved.Bytes(), &manifest); err != nil {
		return err
	}
	if err := publishSame(filepath.Join(c.StateDir, "batches", s.Batch+".json"), manifest); err != nil {
		return err
	}
	if previous, err := loadState(c.StateDir); err == nil {
		v := makeView(previous, s.Batch)
		if len(v.Tasks) == len(manifest.Jobs) && v.Statuses["queued"]+v.Statuses["running"] == 0 {
			return finishScenario(previous, s.Batch, dir, time.Now(), true, "existing completed batch; no replay", asJSON, out)
		}
	}
	startPool := func() error {
		mcpArgs := map[string]json.RawMessage{}
		for k, v := range map[string]string{"workspace": workspace, "heuristics": s.Heuristics} {
			if v != "" {
				mcpArgs[k], _ = json.Marshal(v)
			}
		}
		_, err := callMCP("mutator_run", mcpArgs)
		return err
	}
	active, err := poolActive(c.StateDir)
	if err != nil {
		return err
	}
	if !active {
		if err := startPool(); err != nil {
			return err
		}
	}
	start := time.Now()
	lastStart, restarts := start, 0
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(time.Duration(s.WaitTimeoutSec) * time.Second)
	defer timeout.Stop()
	var state *State
	for {
		state, err = loadState(c.StateDir)
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err == nil {
			v := makeView(state, s.Batch)
			if len(v.Tasks) == len(manifest.Jobs) && v.Statuses["queued"]+v.Statuses["running"] == 0 {
				return finishScenario(state, s.Batch, dir, start, true, "", asJSON, out)
			}
		}
		if time.Since(lastStart) > 5*time.Second {
			active, err := poolActive(c.StateDir)
			if err != nil {
				return err
			}
			if !active {
				// Пул мог штатно завершиться между публикацией пакета и проверкой.
				// Повторяется запуск контроллера, а не уже исполненных задач.
				if restarts < 1 {
					if err := startPool(); err != nil {
						return err
					}
					lastStart = time.Now()
					restarts++
					continue
				}
				if state == nil {
					state = &State{Config: c, Entries: map[string]*Entry{}}
				}
				_ = finishScenario(state, s.Batch, dir, start, false, "runner is not active; inspect out/runner.log", asJSON, out)
				return &CommandError{Code: 3, Message: "runner stopped before scenario completion"}
			}
		}
		select {
		case <-ctx.Done():
			if state == nil {
				state = &State{Config: c, Entries: map[string]*Entry{}}
			}
			_ = finishScenario(state, s.Batch, dir, start, false, "client interrupted; tasks are not cancelled", asJSON, out)
			return &CommandError{Code: 130, Message: "scenario wait interrupted"}
		case <-timeout.C:
			if state == nil {
				state = &State{Config: c, Entries: map[string]*Entry{}}
			}
			_ = finishScenario(state, s.Batch, dir, start, false, "wait timed out; tasks are not cancelled", asJSON, out)
			return &CommandError{Code: 4, Message: "scenario wait timed out"}
		case <-ticker.C:
		}
	}
}

func poolActive(stateDir string) (bool, error) {
	b := infrastructure.Backend{}
	root, err := b.LockRoot()
	if err != nil {
		return false, err
	}
	f, err := b.AcquireLock(filepath.Join(root, "runner.lock"))
	if err == nil {
		f.Close()
		return false, nil
	}
	if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
		return false, err
	}
	var active struct {
		StateDir string `json:"state_dir"`
	}
	if err := decodeFile(filepath.Join(root, "active.json"), &active); err != nil {
		return false, err
	}
	if active.StateDir != stateDir {
		return false, errors.New("another workspace owns the pool: " + active.StateDir)
	}
	return true, nil
}

func finishScenario(s *State, batch, dir string, start time.Time, finished bool, note string, asJSON bool, out io.Writer) error {
	v := makeView(s, batch)
	summary := ScenarioSummary{Version: 1, Batch: batch, Finished: finished, Success: finished, ElapsedSec: time.Since(start).Seconds(),
		Statuses: v.Statuses, Counts: v.Counts, Failures: []FailureSummary{}, ReportJSON: filepath.Join(dir, "report.json"),
		ReportMarkdown: filepath.Join(dir, "report.md"), Heuristics: filepath.Join(dir, "heuristics.json"), Note: note}
	summary.ArtifactsDir = filepath.Join(s.Config.StateDir, "artifacts")
	summary.Logs = map[string]string{}
	for _, e := range v.Tasks {
		if e.Attempt > 0 {
			summary.Logs[e.Job.ID] = filepath.Join(summary.ArtifactsDir, e.Job.ID, fmt.Sprintf("attempt-%d", e.Attempt), "output.log")
		}
		if domain.Terminal(e.Status) && e.Status != "succeeded" {
			summary.Success = false
			summary.Failures = append(summary.Failures, FailureSummary{ID: e.Job.ID, Status: e.Status, Reason: e.Reason,
				Log: filepath.Join(s.Config.StateDir, "artifacts", e.Job.ID, fmt.Sprintf("attempt-%d", e.Attempt), "output.log")})
		}
	}
	reports := map[string]any{"report.json": v, "heuristics.json": domain.ExportHeuristics(s), "summary.json": summary}
	for name, value := range reports {
		b, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			return err
		}
		if err := atomicBytes(filepath.Join(dir, name), append(b, '\n')); err != nil {
			return err
		}
	}
	if err := atomicBytes(summary.ReportMarkdown, []byte(markdownReport(filterState(s, batch)))); err != nil {
		return err
	}
	if asJSON {
		if err := json.NewEncoder(out).Encode(summary); err != nil {
			return err
		}
	} else {
		if _, err := fmt.Fprintf(out, "batch=%s finished=%t success=%t states=%v report=%s logs_dir=%s\n", batch, finished, summary.Success, summary.Statuses, summary.ReportMarkdown, summary.ArtifactsDir); err != nil {
			return err
		}
	}
	if finished && !summary.Success {
		return &CommandError{Code: 1, Message: "scenario completed with unsuccessful tasks"}
	}
	return nil
}
