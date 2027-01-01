//go:build linux

package infrastructure

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func TestCompletionWebhookAcknowledgementAndExplicitRetry(t *testing.T) {
	run := t.TempDir()
	var calls atomic.Int32
	var fail atomic.Bool
	fail.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer synthetic" ||
			r.Header.Get("X-Mutator-Event-ID") != "event-1" {
			t.Error("missing delivery metadata")
		}
		var event domain.CompletionEvent
		if json.NewDecoder(r.Body).Decode(&event) != nil || event.ID != "event-1" {
			t.Error("invalid completion body")
		}
		if fail.Load() {
			w.WriteHeader(503)
		} else {
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	t.Setenv("NOTIFY_AUTH", "Bearer synthetic")
	c := domain.NotificationConfig{Version: 1, Webhook: server.URL, TimeoutSec: 1,
		HeadersEnv: map[string]string{"Authorization": "NOTIFY_AUTH"}}
	event := domain.CompletionEvent{Version: 1, ID: "event-1", Type: "mutator.external.completed", Complete: true, Success: true}
	first := DeliverCompletion(run, c, event)
	if first.Status != "failed" || first.Attempt != 1 || calls.Load() != 1 {
		t.Fatal(first, calls.Load())
	}
	fail.Store(false)
	second := DeliverCompletion(run, c, event)
	if second.Status != "delivered" || second.Attempt != 2 || calls.Load() != 2 || !event.Success {
		t.Fatal(second, calls.Load())
	}
	b, err := os.ReadFile(filepath.Join(run, "notification.json"))
	if err != nil || string(b) == "" {
		t.Fatal(err)
	}
	if first.EventID != second.EventID {
		t.Fatal("retry changed event identity")
	}
}

func TestCompletionWebhookDoesNotFollowRedirect(t *testing.T) {
	var redirected atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
	}))
	defer target.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	delivery := DeliverCompletion(t.TempDir(), domain.NotificationConfig{Version: 1, Webhook: server.URL},
		domain.CompletionEvent{Version: 1, ID: "event-redirect"})
	if delivery.Status != "failed" || redirected.Load() != 0 {
		t.Fatal(delivery, redirected.Load())
	}
}

func TestCompletionCommandConsumesStdinAndTimeoutIsFailure(t *testing.T) {
	run := t.TempDir()
	c := domain.NotificationConfig{Version: 1, TimeoutSec: 1,
		Command: []string{"/bin/sh", "-c", "cat > received.json"}}
	event := domain.CompletionEvent{Version: 1, ID: "command-event", Complete: true}
	if result := DeliverCompletion(run, c, event); result.Status != "delivered" {
		t.Fatal(result)
	}
	var received domain.CompletionEvent
	if err := decodeFile(filepath.Join(run, "received.json"), &received); err != nil || received.ID != event.ID {
		t.Fatal(received, err)
	}
	c.Command = []string{"/bin/sh", "-c", "sleep 20"}
	if result := DeliverCompletion(run, c, event); result.Status != "failed" {
		t.Fatal("timeout counted as delivery", result)
	}
}
