package domain

import "testing"

func TestNotificationConfigRequiresOneExplicitTransport(t *testing.T) {
	for _, c := range []NotificationConfig{
		{Version: 1},
		{Version: 1, Command: []string{"/bin/true"}, Webhook: "https://example.test/event"},
		{Version: 1, Command: []string{"relative"}},
		{Version: 1, Webhook: "file:///tmp/event"},
		{Version: 1, Webhook: "https://user:password@example.test/event"},
		{Version: 1, Webhook: "https://example.test/event#fragment"},
		{Version: 1, Webhook: "https://example.test/event", TimeoutSec: 61},
		{Version: 1, Webhook: "https://example.test/event", Headers: map[string]string{"X-Test": "bad\r\nvalue"}},
		{Version: 1, Webhook: "https://example.test/event", Headers: map[string]string{"Content-Length": "1"}},
		{Version: 1, Webhook: "https://example.test/event", Headers: map[string]string{"X-Test": "a"}, HeadersEnv: map[string]string{"x-test": "TOKEN"}},
	} {
		if err := ValidateNotificationConfig(c); err == nil {
			t.Fatalf("accepted unsafe config: %+v", c)
		}
	}
	for _, c := range []NotificationConfig{
		{Version: 1, Command: []string{"/bin/true"}},
		{Version: 1, Webhook: "http://127.0.0.1/event"},
		{Version: 1, Webhook: "https://example.test/event", HeadersEnv: map[string]string{"Authorization": "NOTIFY_AUTH"}},
	} {
		if err := ValidateNotificationConfig(c); err != nil {
			t.Fatal(err)
		}
	}
}
