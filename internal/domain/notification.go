package domain

import (
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"time"
)

type NotificationConfig struct {
	Version    int               `json:"version"`
	Command    []string          `json:"command,omitempty"`
	Webhook    string            `json:"webhook,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	HeadersEnv map[string]string `json:"headers_env,omitempty"`
	TimeoutSec int               `json:"timeout_sec,omitempty"`
}

type CompletionEvent struct {
	Version   int       `json:"version"`
	ID        string    `json:"id"`
	Type      string    `json:"type"`
	Created   time.Time `json:"created"`
	Workspace string    `json:"workspace"`
	Batch     string    `json:"batch"`
	Run       string    `json:"run"`
	Complete  bool      `json:"complete"`
	Success   bool      `json:"success"`
	Status    string    `json:"execution_status"`
	Report    string    `json:"report"`
	ReportURI string    `json:"report_uri"`
}

type NotificationDelivery struct {
	Version int       `json:"version"`
	EventID string    `json:"event_id"`
	Status  string    `json:"status"`
	Attempt int       `json:"attempt"`
	Updated time.Time `json:"updated"`
	Error   string    `json:"error,omitempty"`
}

func ValidateNotificationConfig(c NotificationConfig) error {
	if c.Version != 1 || (len(c.Command) == 0) == (c.Webhook == "") ||
		c.TimeoutSec < 0 || c.TimeoutSec > 60 {
		return errors.New("notification requires version=1, exactly one command/webhook and timeout_sec=0..60 (0 means 10)")
	}
	if len(c.Command) > 0 {
		if !filepath.IsAbs(c.Command[0]) || len(c.Headers)+len(c.HeadersEnv) > 0 {
			return errors.New("notification command must be absolute; headers apply only to webhooks")
		}
		for _, arg := range c.Command {
			if strings.ContainsRune(arg, 0) {
				return errors.New("notification command contains NUL")
			}
		}
	}
	if c.Webhook != "" {
		u, err := url.Parse(c.Webhook)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" ||
			u.User != nil || u.Fragment != "" {
			return errors.New("webhook must be an absolute http(s) URL without userinfo or fragment")
		}
	}
	seen := map[string]bool{}
	for _, headers := range []map[string]string{c.Headers, c.HeadersEnv} {
		for key, value := range headers {
			name := strings.ToLower(key)
			if name == "" || seen[name] || strings.IndexFunc(key, func(r rune) bool {
				return !strings.ContainsRune("!#$%&'*+-.^_`|~0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", r)
			}) >= 0 {
				return errors.New("invalid or duplicate notification header")
			}
			switch name {
			case "host", "content-length", "transfer-encoding", "content-type", "x-mutator-event-id":
				return errors.New("reserved notification header")
			}
			seen[name] = true
			if strings.ContainsAny(value, "\r\n\x00") {
				return errors.New("invalid notification header value")
			}
		}
	}
	for _, variable := range c.HeadersEnv {
		if variable == "" || strings.IndexFunc(variable, func(r rune) bool {
			return !strings.ContainsRune("_0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", r)
		}) >= 0 {
			return errors.New("headers_env values must be environment variable names")
		}
	}
	return nil
}
