//go:build linux

package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

type mutationPreparedView struct {
	Version  int    `json:"version"`
	Run      string `json:"run"`
	Batch    string `json:"batch"`
	Scenario string `json:"scenario"`
	Catalog  string `json:"catalog"`
}

type mutationReport struct {
	Version           int                                      `json:"version"`
	Batch             string                                   `json:"batch"`
	Fingerprint       string                                   `json:"input_fingerprint"`
	Complete          bool                                     `json:"complete"`
	Success           bool                                     `json:"success"`
	Selected          []string                                 `json:"selected"`
	Results           map[string]infrastructure.MutationResult `json:"results"`
	Counts            map[string]int                           `json:"counts"`
	Added             []string                                 `json:"added,omitempty"`
	Changed           []string                                 `json:"changed,omitempty"`
	NotSelected       []string                                 `json:"not_selected,omitempty"`
	BuildCacheWarning string                                   `json:"build_cache_warning,omitempty"`
}

func mutationCLI(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: mutator mutation generate|plan|validate|prepare|run|report or validate-external|prepare-external|report-external; see docs/mutation.md and docs/external-engine.md")
	}
	if args[0] == "generate" {
		return mutationGenerateCLI(args[1:], out)
	}
	if args[0] == "plan" {
		return mutationPlanCLI(args[1:], out)
	}
	if args[0] == "validate-external" || args[0] == "prepare-external" || args[0] == "report-external" ||
		args[0] == "run-external" || args[0] == "wait-external" || args[0] == "notify-external" {
		return externalMutationCLI(args, out)
	}
	action := args[0]
	f := flag.NewFlagSet("mutation "+action, flag.ContinueOnError)
	f.SetOutput(out)
	workspace := f.String("workspace", ".", "workspace containing configs/host.json")
	planPath := f.String("plan", "", "client-owned mutation plan")
	mutants := f.String("mutants", "", "explicit comma-separated mutant IDs; no implicit full run")
	runPath := f.String("run", "", "prepared run directory (report only)")
	baseline := f.String("baseline", "", "previous mutation report for status comparison (report only)")
	coverage := f.String("coverage", "", "optional coverage manifest (prepare and run only)")
	_ = f.Bool("json", true, "JSON output")
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if action != "validate" && action != "prepare" && action != "run" && action != "report" {
		return errors.New("unknown mutation action")
	}
	if *coverage != "" && action != "prepare" && action != "run" {
		return errors.New("--coverage requires mutation prepare or run")
	}
	ws, err := filepath.Abs(*workspace)
	if err != nil {
		return err
	}
	if action == "report" {
		if *runPath == "" {
			return errors.New("--run is required for mutation report")
		}
		run, err := filepath.Abs(*runPath)
		if err != nil {
			return err
		}
		return writeMutationReport(ws, run, *baseline, out)
	}
	if *runPath != "" || *baseline != "" {
		return errors.New("--run and --baseline are only valid for mutation report")
	}
	c, err := loadConfig(filepath.Join(ws, "configs", "host.json"))
	if err != nil {
		return err
	}
	if *planPath == "" {
		return errors.New("--plan is required")
	}
	planFile, err := filepath.Abs(*planPath)
	if err != nil {
		return err
	}
	selected := splitNames(*mutants)
	p, err := infrastructure.LoadMutationPlan(planFile, selected, c)
	if err != nil {
		return err
	}
	if domain.MutationControlResources(p, selected).MemoryMiB > c.MemoryMiB {
		return errors.New("mutation task memory exceeds pool budget")
	}
	if action == "validate" {
		count, err := infrastructure.ValidateMutationInputs(p, selected)
		if err != nil {
			return err
		}
		report := map[string]any{
			"version": 1, "valid": true, "selected": selected, "snapshot_files": count,
			"note": "commands and anchors checked; no tests executed; cgroup readiness not checked"}
		if len(p.BuildSteps) != 0 {
			orders := map[string][]string{}
			for _, name := range domain.SelectedMutationProfiles(p, selected) {
				targets := domain.EffectiveMutationProfile(p, name).BuildTargets
				order, err := domain.MutationBuildOrder(p.BuildSteps, targets)
				if err != nil {
					return err
				}
				if len(order) != 0 {
					orders[name] = order
				}
			}
			report["build_order"] = orders
		}
		return json.NewEncoder(out).Encode(report)
	}
	if *coverage != "" {
		p, err = infrastructure.PrioritizeMutationCoverage(p, selected, *coverage)
		if err != nil {
			return err
		}
	}
	prepared, err := prepareMutationScenario(c, p, selected)
	if err != nil {
		return err
	}
	if action == "prepare" {
		return json.NewEncoder(out).Encode(prepared)
	}
	var executionOutput discardCapture
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	scenarioErr := scenario(ctx, ws, prepared.Scenario, false, true, &executionOutput)
	if scenarioErr != nil && ExitCode(scenarioErr) != 1 {
		// Незавершённый прогон не выдаётся за предметный финальный отчёт.
		_ = json.NewEncoder(out).Encode(map[string]any{
			"run": prepared.Run, "batch": prepared.Batch, "scenario": prepared.Scenario,
			"finished": false, "error": scenarioErr.Error(), "scenario_output": executionOutput.String()})
		return scenarioErr
	}
	return writeMutationReport(ws, prepared.Run, "", out)
}

// Сценарий возвращает компактную сводку; ограничение не даёт копить случайный большой вывод.
type discardCapture struct{ data []byte }

func (b *discardCapture) Write(p []byte) (int, error) {
	if len(b.data) < 65536 {
		n := 65536 - len(b.data)
		if n > len(p) {
			n = len(p)
		}
		b.data = append(b.data, p[:n]...)
	}
	return len(p), nil
}

func (b *discardCapture) String() string { return string(b.data) }

func prepareMutationScenario(c Config, p domain.MutationPlan, selected []string) (mutationPreparedView, error) {
	batch := infrastructure.MutationBatchID()
	run := filepath.Join(c.StateDir, "mutations", batch)
	view := mutationPreparedView{Version: 1, Run: run, Batch: batch,
		Scenario: filepath.Join(run, "scenario.json"), Catalog: filepath.Join(run, "catalog.json")}
	prepared, err := infrastructure.PrepareMutationWithBuildCache(p, selected, run, batch, c.MutationBuildCacheScope)
	if err != nil {
		return view, err
	}
	exe, err := os.Executable()
	if err != nil {
		return view, err
	}
	catalog := Catalog{Version: 1, Groups: map[string]Selection{}}
	ids := append([]string{"M0"}, selected...)
	mutants := domain.IndexMutations(p)
	for _, id := range ids {
		m := mutants[id]
		effective := domain.EffectiveMutationProfile(p, m.Profile)
		effective.Tests = domain.MutationTestsFor(effective.Tests, m)
		r, env := effective.Resources, effective.Env
		var profileData any = effective
		targets := effective.BuildTargets
		if id == "M0" {
			r, env = domain.MutationControlResources(p, selected), p.Env
			controls := map[string]domain.MutationExecutionProfile{}
			targets = nil
			for _, name := range domain.SelectedMutationProfiles(p, selected) {
				controls[name] = domain.EffectiveMutationProfile(p, name)
				for _, target := range controls[name].BuildTargets {
					if !slices.Contains(targets, target) {
						targets = append(targets, target)
					}
				}
			}
			profileData = controls
		}
		buildOrder, err := domain.MutationBuildOrder(p.BuildSteps, targets)
		if err != nil {
			return view, err
		}
		var buildGraph map[string]domain.MutationBuildStep
		if len(buildOrder) != 0 {
			buildGraph = make(map[string]domain.MutationBuildStep, len(buildOrder))
			for _, step := range buildOrder {
				buildGraph[step] = p.BuildSteps[step]
			}
		}
		// В ключе стоимости нет ID мутанта и batch: совместимые задания
		// одного профиля накапливают общую историю, M0 остаётся отдельным.
		keyData, err := json.Marshal(struct {
			Control    bool
			Execution  any
			Tools      map[string]string
			BuildGraph map[string]domain.MutationBuildStep `json:"build_graph,omitempty"`
		}{id == "M0", profileData, prepared.ToolHashes, buildGraph})
		if err != nil {
			return view, err
		}
		profile := sha256.Sum256(keyData)
		j := Job{Version: 1, ID: id, Profile: "mutation-" + hex.EncodeToString(profile[:12]),
			Command: []string{exe, "__mutation-worker", "--run", run, "--id", id},
			Dir:     filepath.Join(run, "tasks", id), Env: env,
			Cores: r.Cores, Threads: r.Threads, MemoryMiB: r.MemoryMiB,
			Pids: r.Pids, TimeoutSec: r.TimeoutSec}
		if id != "M0" {
			j.DependsOn = []string{"M0"}
		}
		if err := domain.ValidateJob(j); err != nil {
			return view, err
		}
		catalog.Tests = append(catalog.Tests, j)
	}
	s := Scenario{Version: 1, Batch: batch, Catalog: view.Catalog,
		Selection: Selection{Tests: ids}, WaitTimeoutSec: 86400}
	if err := publishJSON(view.Catalog, catalog); err != nil {
		return view, err
	}
	if err := publishJSON(view.Scenario, s); err != nil {
		return view, err
	}
	return view, nil
}

func mutationWorkerCLI(args []string, out io.Writer) error {
	f := flag.NewFlagSet("__mutation-worker", flag.ContinueOnError)
	run := f.String("run", "", "prepared run")
	id := f.String("id", "", "worker ID")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !filepath.IsAbs(*run) || !domain.SafeID(*id) || f.NArg() != 0 {
		return errors.New("worker requires absolute run and safe ID")
	}
	r, err := infrastructure.ExecuteMutation(*run, *id, out)
	if err != nil {
		r.Reason = err.Error()
	}
	if saveErr := infrastructure.SaveMutationResult(*run, r); saveErr != nil {
		return saveErr
	}
	if err != nil || !infrastructure.MutationSucceeded(r.Status) {
		return &CommandError{Code: 1, Message: fmt.Sprintf("%s: %s (%s)", r.ID, r.Status, r.Reason)}
	}
	// Файл счётчиков предназначен планировщику; предметный отчёт хранится отдельно.
	if result := os.Getenv("MUTATOR_RESULT_FILE"); result != "" {
		if err := publishJSON(result, map[string]any{"counts": map[string]int64{r.Status: 1}}); err != nil {
			return err
		}
	}
	return json.NewEncoder(out).Encode(r)
}

func writeMutationReport(workspace, run, baseline string, out io.Writer) error {
	prepared, err := infrastructure.ReadPreparedMutation(run)
	if err != nil {
		return err
	}
	c, err := loadConfig(filepath.Join(workspace, "configs", "host.json"))
	if err != nil {
		return err
	}
	state, stateErr := loadState(c.StateDir)
	report := mutationReport{Version: 1, Batch: prepared.Batch, Fingerprint: prepared.Fingerprint, Complete: true, Success: true,
		Selected: prepared.Selected, Results: map[string]infrastructure.MutationResult{}, Counts: map[string]int{}}
	for _, id := range append([]string{"M0"}, prepared.Selected...) {
		r, resultErr := infrastructure.ReadMutationResult(run, id)
		var entry *Entry
		if stateErr == nil {
			entry = state.Entries[prepared.Batch+"."+id]
		}
		if entry == nil || !domain.Terminal(entry.Status) {
			r = infrastructure.MutationResult{ID: id, Status: "pending", ExitCode: -1}
			if entry != nil {
				r.Status, r.Reason = entry.Status, entry.Reason
			}
			report.Complete = false
		} else if entry.Status != "succeeded" && entry.Status != "failed" {
			// OOM/тайм-аут важнее успевшего записаться предметного результата.
			r = infrastructure.MutationResult{ID: id, Status: entry.Status, Reason: entry.Reason, ExitCode: entry.ExitCode}
		} else if resultErr != nil {
			r = infrastructure.MutationResult{ID: id, Status: "infrastructure_error", Reason: resultErr.Error(), ExitCode: entry.ExitCode}
		} else if entry.Status == "failed" && infrastructure.MutationSucceeded(r.Status) {
			r.Status, r.Reason = "infrastructure_error", entry.Reason
		}
		if entry != nil {
			r.PeakMiB = entry.PeakMiB
			r.CPUUsec = entry.CPUUsec
			if !entry.Started.IsZero() && !entry.Finished.IsZero() {
				r.DurationSec = entry.Finished.Sub(entry.Started).Seconds()
			}
		}
		report.Results[id] = r
		report.Counts[r.Status]++
		report.Success = report.Success && infrastructure.MutationSucceeded(r.Status)
	}
	report.Success = report.Success && report.Complete
	if baseline != "" {
		var previous mutationReport
		if err := decodeFile(baseline, &previous); err != nil {
			return err
		}
		if previous.Version != 1 || !previous.Complete || previous.Results == nil {
			return errors.New("baseline must be a complete version=1 mutation report")
		}
		for _, id := range prepared.Selected {
			old, exists := previous.Results[id]
			if !exists {
				report.Added = append(report.Added, id)
			} else if old.Status != report.Results[id].Status {
				report.Changed = append(report.Changed, id)
			}
		}
		for _, id := range previous.Selected {
			if _, selected := report.Results[id]; !selected {
				report.NotSelected = append(report.NotSelected, id)
			}
		}
	}
	control := report.Results["M0"]
	if prepared.BuildCacheScope != "" && prepared.BuildCacheScope == c.MutationBuildCacheScope &&
		run == filepath.Join(c.StateDir, "mutations", prepared.Batch) && control.Status == "baseline_clean" {
		if err := infrastructure.PublishMutationBuildCache(run, prepared); err != nil {
			report.BuildCacheWarning = err.Error()
		}
	}
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := atomicBytes(filepath.Join(run, "report.json"), append(b, '\n')); err != nil {
		return err
	}
	if err := json.NewEncoder(out).Encode(report); err != nil {
		return err
	}
	if !report.Complete {
		return &CommandError{Code: 3, Message: "mutation batch is not complete"}
	}
	if !report.Success {
		return &CommandError{Code: 1, Message: "mutation checks failed"}
	}
	return nil
}
