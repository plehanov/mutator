//go:build linux

package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

func externalReportURI(path string) string {
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func startExternalRun(workspace, run string, detach bool, notification *domain.NotificationConfig, out io.Writer) error {
	delivery := domain.NotificationDelivery{Version: 1, Status: "not_configured", Updated: time.Now().UTC()}
	if notification != nil {
		if err := publishJSON(filepath.Join(run, "notify-config.json"), notification); err != nil {
			return err
		}
		delivery.Status = "pending"
	}
	if err := publishJSON(filepath.Join(run, "notification.json"), delivery); err != nil {
		return err
	}
	initial, err := readExternalFinalReport(workspace, run)
	if err != nil {
		return err
	}
	if err := saveExternalFinalReport(initial); err != nil {
		return err
	}
	if !detach {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return executeExternalMonitor(ctx, workspace, run, out)
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	log, err := os.OpenFile(filepath.Join(run, "monitor.log"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer log.Close()
	cmd := exec.Command(exe, "__external-mutation-monitor", "--workspace", workspace, "--run", run)
	cmd.Stdout, cmd.Stderr, cmd.SysProcAttr = log, log, &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	initial.ExecutionStatus, initial.MonitorPID = "starting", cmd.Process.Pid
	initial.Note = "Background monitor started; this is not execution completion. Notification delivery is tracked separately."
	// После запуска дочернего процесса родитель не переписывает его финальный summary.
	return emitExternalFinalReport(initial, out)
}

func externalMonitorCLI(args []string, out io.Writer) error {
	// Внутренний вызов использует тот же разбор путей, но не создаёт новый пакет.
	var workspace, run string
	if len(args) != 4 || args[0] != "--workspace" || args[2] != "--run" {
		return errors.New("internal monitor requires --workspace DIR --run DIR")
	}
	workspace, run = args[1], args[3]
	if !filepath.IsAbs(workspace) || !filepath.IsAbs(run) {
		return errors.New("monitor paths must be absolute")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return executeExternalMonitor(ctx, workspace, run, out)
}

func executeExternalMonitor(ctx context.Context, workspace, run string, out io.Writer) error {
	lease, err := (infrastructure.Backend{}).AcquireLock(filepath.Join(run, "external-monitor.lock"))
	if err != nil {
		return err
	}
	defer lease.Close()
	var existing domain.CompletionEvent
	if err := decodeFile(filepath.Join(run, "completion.json"), &existing); err == nil {
		// Завершённый монитор нельзя использовать для повторной отправки события.
		return externalMutationReportCLI(workspace, run, out)
	} else if !os.IsNotExist(err) {
		return err
	}
	var captured discardCapture
	scenarioErr := scenario(ctx, workspace, filepath.Join(run, "scenario.json"), false, true, &captured)
	if scenarioErr != nil {
		fmt.Fprintf(os.Stderr, "Scenario monitor: %v\n%s\n", scenarioErr, captured.String())
	}
	report, reportErr := readExternalFinalReport(workspace, run)
	if reportErr != nil {
		// Не выдаём ошибку чтения состояния за завершение проверок.
		report = externalFinalReport{Version: 1, Workspace: workspace, Batch: filepath.Base(run), Run: run,
			ExecutionStatus: "unknown", Report: filepath.Join(run, "summary.json"),
			Completion: filepath.Join(run, "completion.json"), Counts: map[string]int64{}}
		report.ReportURI = externalReportURI(report.Report)
	}
	if !report.Complete {
		report.Note = "Monitor stopped before execution completed; tasks are not automatically cancelled. Inspect monitor.log."
	}
	if err := saveExternalFinalReport(report); err != nil {
		return err
	}
	kind := "mutator.external.completed"
	if !report.Complete {
		kind = "mutator.external.monitor_stopped"
	}
	event := domain.CompletionEvent{Version: 1, ID: report.Batch + "." + kind, Type: kind, Created: time.Now().UTC(),
		Workspace: workspace, Batch: report.Batch, Run: run, Complete: report.Complete, Success: report.Success,
		Status: report.ExecutionStatus, Report: report.Report, ReportURI: report.ReportURI}
	if err := publishJSON(filepath.Join(run, "completion.json"), event); err != nil {
		return err
	}
	notificationPath := filepath.Join(run, "notify-config.json")
	if _, err := os.Stat(notificationPath); err == nil {
		config, configErr := infrastructure.LoadNotificationConfig(notificationPath)
		var delivery domain.NotificationDelivery
		if configErr != nil {
			delivery = domain.NotificationDelivery{Version: 1, EventID: event.ID, Status: "failed",
				Error: "notification configuration or environment is no longer available", Updated: time.Now().UTC()}
			b, err := marshalNotificationDelivery(delivery)
			if err != nil {
				return err
			}
			if err := atomicBytes(filepath.Join(run, "notification.json"), b); err != nil {
				return err
			}
		} else {
			delivery = infrastructure.DeliverCompletion(run, config, event)
		}
		report.Notification = &delivery
	} else if !os.IsNotExist(err) {
		return err
	} else {
		delivery := domain.NotificationDelivery{Version: 1, EventID: event.ID,
			Status: "not_configured", Updated: time.Now().UTC()}
		if report.Notification != nil && report.Notification.Status == "pending" {
			delivery.Status, delivery.Error = "failed", "configured notification file is no longer available"
		}
		b, err := marshalNotificationDelivery(delivery)
		if err != nil {
			return err
		}
		if err := atomicBytes(filepath.Join(run, "notification.json"), b); err != nil {
			return err
		}
		report.Notification = &delivery
	}
	if err := saveExternalFinalReport(report); err != nil {
		return err
	}
	emitErr := emitExternalFinalReport(report, out)
	if reportErr != nil {
		return reportErr
	}
	if scenarioErr != nil && !report.Complete {
		return scenarioErr
	}
	return emitErr
}

func waitExternalCLI(workspace, run string, seconds int, out io.Writer) error {
	ws, err := filepath.Abs(workspace)
	if err != nil {
		return err
	}
	run, err = filepath.Abs(run)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	timer := time.NewTimer(time.Duration(seconds) * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		report, err := readExternalFinalReport(ws, run)
		if err != nil {
			return err
		}
		// Для run-external ждём также попытку доставки, но не называем её гарантированной.
		settled := report.Notification == nil
		if report.Notification != nil && report.Notification.Status != "pending" {
			_, eventErr := os.Stat(report.Completion)
			settled = eventErr == nil
		}
		if report.Complete && settled {
			if err := saveExternalFinalReport(report); err != nil {
				return err
			}
			return emitExternalFinalReport(report, out)
		}
		select {
		case <-ctx.Done():
			_ = emitExternalFinalReport(report, out)
			return &CommandError{Code: 130, Message: "external wait interrupted; tasks are not cancelled"}
		case <-timer.C:
			_ = emitExternalFinalReport(report, out)
			return &CommandError{Code: 4, Message: "external wait timed out; tasks are not cancelled"}
		case <-ticker.C:
		}
	}
}

func retryExternalNotification(run, configPath string, out io.Writer) error {
	run, err := filepath.Abs(run)
	if err != nil {
		return err
	}
	config, err := infrastructure.LoadNotificationConfig(configPath)
	if err != nil {
		return err
	}
	var event domain.CompletionEvent
	if err := decodeFile(filepath.Join(run, "completion.json"), &event); err != nil {
		return err
	}
	if event.Version != 1 || event.Run != run ||
		(event.Type != "mutator.external.completed" && event.Type != "mutator.external.monitor_stopped") {
		return errors.New("invalid completion event")
	}
	delivery := infrastructure.DeliverCompletion(run, config, event)
	return emitNotificationDelivery(delivery, out)
}

func marshalNotificationDelivery(delivery domain.NotificationDelivery) ([]byte, error) {
	b, err := json.MarshalIndent(delivery, "", "  ")
	return append(b, '\n'), err
}

func emitNotificationDelivery(delivery domain.NotificationDelivery, out io.Writer) error {
	if err := json.NewEncoder(out).Encode(delivery); err != nil {
		return err
	}
	if delivery.Status != "delivered" {
		return &CommandError{Code: 2, Message: "notification delivery failed; checks were not rerun"}
	}
	return nil
}
