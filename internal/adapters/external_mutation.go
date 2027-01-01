//go:build linux

package adapters

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

func externalMutationCLI(args []string, out io.Writer) error {
	f := flag.NewFlagSet("mutation "+args[0], flag.ContinueOnError)
	f.SetOutput(out)
	workspace := f.String("workspace", ".", "existing configured workspace")
	config := f.String("config", "", "external-engine bridge configuration")
	mutants := f.String("mutants", "", "explicit comma-separated mutant IDs")
	runPath := f.String("run", "", "prepared external run (report-external only)")
	detach := f.Bool("detach", false, "run an external scenario in a local background monitor")
	notify := f.String("notify", "", "notification config: webhook or absolute command")
	noNotify := f.Bool("no-notify", false, "explicitly store completion without delivering a notification")
	waitTimeout := f.Int("wait-timeout-sec", 86400, "scenario/wait timeout (1..604800 seconds)")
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
	if *waitTimeout < 1 || *waitTimeout > 604800 || (*notify != "" && *noNotify) {
		return errors.New("invalid wait timeout or conflicting --notify/--no-notify")
	}
	if args[0] == "report-external" || args[0] == "wait-external" || args[0] == "notify-external" {
		if *runPath == "" || *config != "" || *mutants != "" || *detach || *noNotify {
			return errors.New("report/wait/notify-external requires --run, not --config, --mutants or --detach")
		}
		if args[0] == "notify-external" {
			if *notify == "" {
				return errors.New("notify-external requires --notify CONFIG; checks are never rerun")
			}
			return retryExternalNotification(*runPath, *notify, out)
		}
		if *notify != "" {
			return errors.New("--notify is only valid for run-external or notify-external")
		}
		if args[0] == "wait-external" {
			return waitExternalCLI(*workspace, *runPath, *waitTimeout, out)
		}
		return externalMutationReportCLI(*workspace, *runPath, out)
	}
	if args[0] != "run-external" && (*detach || *notify != "" || *noNotify) {
		return errors.New("notification and detach options require run-external")
	}
	if *detach && *notify == "" && !*noNotify {
		return errors.New("--detach requires --notify CONFIG or explicit --no-notify; a saved file is not a delivered notification")
	}
	if *config == "" || *runPath != "" {
		return errors.New("--config and explicit --mutants are required; no positional arguments")
	}
	ws, err := filepath.Abs(*workspace)
	if err != nil {
		return err
	}
	configPath, err := filepath.Abs(*config)
	if err != nil {
		return err
	}
	c, err := loadConfig(filepath.Join(ws, "configs", "host.json"))
	if err != nil {
		return err
	}
	selected := splitNames(*mutants)
	p, err := infrastructure.LoadExternalMutationPlan(configPath, selected, c)
	if err != nil {
		return err
	}
	if p.Resources.MemoryMiB > c.MemoryMiB {
		return errors.New("external engine memory exceeds pool budget; include all internal workers")
	}
	var notification *domain.NotificationConfig
	if *notify != "" {
		loaded, err := infrastructure.LoadNotificationConfig(*notify)
		if err != nil {
			return err
		}
		notification = &loaded
	}
	if args[0] == "validate-external" {
		return json.NewEncoder(out).Encode(map[string]any{
			"valid": true, "selected": selected,
			"note": "configuration checked; engine, control, mutant IDs and cgroup readiness have not been executed or verified"})
	}
	batch := infrastructure.MutationBatchID()
	run := filepath.Join(c.StateDir, "external-mutations", batch)
	if err := os.MkdirAll(filepath.Dir(run), 0700); err != nil {
		return err
	}
	if err := os.Mkdir(run, 0700); err != nil {
		return err
	}
	threads := p.Resources.Threads
	if threads == 0 {
		threads = p.Resources.Cores
	}
	requestPath := filepath.Join(run, "request.json")
	request := infrastructure.ExternalMutationRequest{Version: 1, Batch: batch, Plan: p, Mutants: selected, Threads: threads,
		ResultFile: filepath.Join(run, "engine-result.json"), ReportFile: filepath.Join(run, "report.json")}
	if err := publishJSON(requestPath, request); err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	identity, err := json.Marshal(struct {
		Plan    domain.ExternalMutationPlan
		Mutants []string
	}{p, selected})
	if err != nil {
		return err
	}
	hash := sha256.Sum256(identity)
	r := p.Resources
	catalogPath, scenarioPath := filepath.Join(run, "catalog.json"), filepath.Join(run, "scenario.json")
	catalog := Catalog{Version: 1, Tests: []Job{{
		Version: 1, ID: "external-mutants", Profile: "external-" + hex.EncodeToString(hash[:12]),
		Command: []string{exe, "__external-mutation-worker", "--request", requestPath},
		Dir:     p.Dir, Env: p.Env, WorkspaceMode: p.WorkspaceMode, Locks: p.Locks,
		Cores: r.Cores, Threads: threads, MemoryMiB: r.MemoryMiB, Pids: r.Pids, TimeoutSec: r.TimeoutSec,
	}}}
	if err := publishJSON(catalogPath, catalog); err != nil {
		return err
	}
	s := Scenario{Version: 1, Batch: batch, Catalog: catalogPath,
		Selection: Selection{Tests: []string{"external-mutants"}}, WaitTimeoutSec: *waitTimeout}
	if *detach {
		// Срок ожидания короткого клиента не должен завершать фоновое наблюдение.
		s.WaitTimeoutSec = 604800
	}
	if err := publishJSON(scenarioPath, s); err != nil {
		return err
	}
	if args[0] == "run-external" {
		return startExternalRun(ws, run, *detach, notification, out)
	}
	return json.NewEncoder(out).Encode(map[string]any{
		"version": 1, "workspace": ws, "run": run, "batch": batch,
		"scenario": scenarioPath, "catalog": catalogPath, "engine_report": request.ReportFile,
		"report": filepath.Join(run, "summary.json"),
		"note":   "prepared only; engine manages safe source copies and mandatory M0; no checks executed"})
}

type externalFinalReport struct {
	Version         int                            `json:"version"`
	Complete        bool                           `json:"complete"`
	Success         bool                           `json:"success"`
	ExecutionStatus string                         `json:"execution_status"`
	Reason          string                         `json:"reason,omitempty"`
	Log             string                         `json:"log,omitempty"`
	Counts          map[string]int64               `json:"counts"`
	EngineReport    *domain.ExternalMutationReport `json:"engine_report,omitempty"`
	Workspace       string                         `json:"workspace,omitempty"`
	Batch           string                         `json:"batch,omitempty"`
	Run             string                         `json:"run,omitempty"`
	Report          string                         `json:"report,omitempty"`
	ReportURI       string                         `json:"report_uri,omitempty"`
	Completion      string                         `json:"completion,omitempty"`
	Notification    *domain.NotificationDelivery   `json:"notification,omitempty"`
	Note            string                         `json:"note,omitempty"`
	MonitorPID      int                            `json:"monitor_pid,omitempty"`
}

func externalMutationReportCLI(workspace, run string, out io.Writer) error {
	report, err := readExternalFinalReport(workspace, run)
	if err != nil {
		return err
	}
	if err := saveExternalFinalReport(report); err != nil {
		return err
	}
	return emitExternalFinalReport(report, out)
}

func readExternalFinalReport(workspace, run string) (externalFinalReport, error) {
	report := externalFinalReport{Version: 1, ExecutionStatus: "pending", Counts: map[string]int64{}}
	ws, err := filepath.Abs(workspace)
	if err != nil {
		return report, err
	}
	run, err = filepath.Abs(run)
	if err != nil {
		return report, err
	}
	var request infrastructure.ExternalMutationRequest
	if err := decodeFile(filepath.Join(run, "request.json"), &request); err != nil {
		return report, err
	}
	if request.Version != 1 || !domain.SafeID(request.Batch) {
		return report, errors.New("invalid external mutation request")
	}
	c, err := loadConfig(filepath.Join(ws, "configs", "host.json"))
	if err != nil {
		return report, err
	}
	report.Workspace, report.Batch, report.Run = ws, request.Batch, run
	report.Report = filepath.Join(run, "summary.json")
	report.ReportURI = externalReportURI(report.Report)
	report.Completion = filepath.Join(run, "completion.json")
	var delivery domain.NotificationDelivery
	if err := decodeFile(filepath.Join(run, "notification.json"), &delivery); err == nil {
		report.Notification = &delivery
	}
	state, err := loadState(c.StateDir)
	if err != nil && !os.IsNotExist(err) {
		return report, err
	}
	if state != nil {
		if entry := state.Entries[request.Batch+".external-mutants"]; entry != nil {
			report.ExecutionStatus, report.Reason = entry.Status, entry.Reason
			report.Complete = domain.Terminal(entry.Status)
			if entry.Attempt > 0 {
				report.Log = filepath.Join(c.StateDir, "artifacts", entry.Job.ID, fmt.Sprintf("attempt-%d", entry.Attempt), "output.log")
			}
			var engine domain.ExternalMutationReport
			resultErr := decodeFile(filepath.Join(run, "report.json"), &engine)
			if resultErr == nil && (engine.Version != 1 || !slices.Equal(engine.Selected, request.Mutants)) {
				resultErr = errors.New("engine report does not match the prepared selection")
			}
			if resultErr == nil {
				report.EngineReport = &engine
			}
			switch {
			case entry.Status == "succeeded" && resultErr == nil && engine.Complete && engine.Success:
				report.Success, report.Counts = true, engine.Counts
			case entry.Status == "failed" && resultErr == nil && !engine.Success:
				report.Counts = engine.Counts
			case report.Complete:
				status := entry.Status
				if status == "succeeded" || status == "failed" {
					status = "infrastructure_error"
				}
				report.Counts[status] = 1
				if report.Reason == "" {
					report.Reason = "scheduler result does not confirm a successful complete engine report"
				}
			}
		}
	}
	if !report.Complete {
		report.Note = "Execution is not complete; success is meaningful only when complete=true."
	}
	return report, nil
}

func saveExternalFinalReport(report externalFinalReport) error {
	b, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	return atomicBytes(report.Report, append(b, '\n'))
}

func emitExternalFinalReport(report externalFinalReport, out io.Writer) error {
	if err := json.NewEncoder(out).Encode(report); err != nil {
		return err
	}
	if report.Complete && !report.Success {
		return &CommandError{Code: 1, Message: "external mutation checks unsuccessful"}
	}
	return nil
}

func externalMutationWorkerCLI(args []string, out io.Writer) error {
	f := flag.NewFlagSet("__external-mutation-worker", flag.ContinueOnError)
	requestPath := f.String("request", "", "prepared external request")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || !filepath.IsAbs(*requestPath) {
		return errors.New("absolute --request is required")
	}
	report, err := infrastructure.ExecuteExternalMutation(*requestPath, out)
	if err != nil {
		report.Reason = err.Error()
		report.Success = false
		report.Counts = map[string]int64{"infrastructure_error": 1}
	}
	// Путь отчёта задан подготовкой, а не произвольным результатом движка.
	reportPath := filepath.Join(filepath.Dir(*requestPath), "report.json")
	b, marshalErr := json.MarshalIndent(report, "", "  ")
	if marshalErr != nil {
		return marshalErr
	}
	if err := atomicBytes(reportPath, append(b, '\n')); err != nil {
		return err
	}
	fmt.Fprintf(out, "External mutation report: %s\n", reportPath)
	if err != nil || !report.Success {
		return &CommandError{Code: 1, Message: "external mutation checks unsuccessful; inspect report.json, not just process exit"}
	}
	if result := os.Getenv("MUTATOR_RESULT_FILE"); result != "" {
		if err := publishJSON(result, map[string]any{"counts": report.Counts}); err != nil {
			return err
		}
	}
	return nil
}
