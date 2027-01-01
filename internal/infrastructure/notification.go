//go:build linux

package infrastructure

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/plehanov/mutator/internal/domain"
)

func LoadNotificationConfig(path string) (domain.NotificationConfig, error) {
	var c domain.NotificationConfig
	if err := decodeFile(path, &c); err != nil {
		return c, err
	}
	if err := domain.ValidateNotificationConfig(c); err != nil {
		return c, err
	}
	if len(c.Command) > 0 {
		info, err := os.Stat(c.Command[0])
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return c, errors.New("notification command is not an executable file")
		}
	}
	if c.TimeoutSec == 0 {
		c.TimeoutSec = 10
	}
	// Проверка до запуска задач; значения секретов не сохраняются в снимке.
	for _, variable := range c.HeadersEnv {
		value, ok := os.LookupEnv(variable)
		if !ok || strings.ContainsAny(value, "\r\n\x00") {
			return c, fmt.Errorf("notification environment variable missing or invalid: %s", variable)
		}
	}
	return c, nil
}

// DeliverCompletion делает одну попытку. Доставка не меняет результат тестов.
func DeliverCompletion(run string, c domain.NotificationConfig, event domain.CompletionEvent) domain.NotificationDelivery {
	delivery := domain.NotificationDelivery{Version: 1, EventID: event.ID, Status: "pending", Updated: time.Now().UTC()}
	lease, err := (Backend{}).AcquireLock(filepath.Join(run, "notification.lock"))
	if err != nil {
		if decodeFile(filepath.Join(run, "notification.json"), &delivery) != nil {
			delivery.Status, delivery.Error = "unknown", "another delivery is active or notification lock is unavailable"
		}
		return delivery
	}
	defer lease.Close()
	var previous domain.NotificationDelivery
	if decodeFile(filepath.Join(run, "notification.json"), &previous) == nil {
		delivery.Attempt = previous.Attempt
	}
	delivery.Attempt++
	path := filepath.Join(run, "notification.json")
	if err := atomicJSON(path, delivery); err != nil {
		delivery.Status, delivery.Error = "failed", "cannot persist notification attempt"
		return delivery
	}
	err = sendCompletion(run, c, event)
	delivery.Updated = time.Now().UTC()
	if err != nil {
		delivery.Status, delivery.Error = "failed", err.Error()
	} else {
		delivery.Status = "delivered"
	}
	if err := atomicJSON(path, delivery); err != nil {
		delivery.Status, delivery.Error = "unknown", "delivery attempted but final state could not be persisted"
	}
	return delivery
}

func sendCompletion(run string, c domain.NotificationConfig, event domain.CompletionEvent) error {
	if err := domain.ValidateNotificationConfig(c); err != nil {
		return err
	}
	timeout := c.TimeoutSec
	if timeout == 0 {
		timeout = 10
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	b, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if c.Webhook != "" {
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Webhook, bytes.NewReader(b))
		if err != nil {
			return errors.New("cannot construct webhook request")
		}
		for key, value := range c.Headers {
			request.Header.Set(key, value)
		}
		for key, variable := range c.HeadersEnv {
			value, ok := os.LookupEnv(variable)
			if !ok || strings.ContainsAny(value, "\r\n\x00") {
				return fmt.Errorf("notification environment variable missing or invalid: %s", variable)
			}
			request.Header.Set(key, value)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Mutator-Event-ID", event.ID)
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		response, err := client.Do(request)
		if err != nil {
			var wrapped *url.Error
			if errors.As(err, &wrapped) {
				err = wrapped.Err
			}
			return fmt.Errorf("webhook delivery failed: %w", err)
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			return fmt.Errorf("webhook returned HTTP %d; redirect not followed", response.StatusCode)
		}
		return nil
	}
	logFile, err := os.OpenFile(filepath.Join(run, "notification.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer logFile.Close()
	log := &cappedLog{f: logFile, remaining: 65536}
	cmd := exec.CommandContext(ctx, c.Command[0], c.Command[1:]...)
	cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = run, bytes.NewReader(append(b, '\n')), log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("notification command failed: %w", err)
	}
	return logFile.Sync()
}
