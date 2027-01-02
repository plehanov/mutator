//go:build linux

package adapters

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
)

func poolMCP(action string, args map[string]json.RawMessage) (string, error) {
	argv := []string{action}
	var fields []string
	switch action {
	case "sync":
		fields = []string{"config", "workload", "source", "dataset"}
	case "clean":
		fields = []string{"config", "dataset"}
	case "inventory":
		fields = []string{"config", "workload", "output"}
	case "plan":
		fields = []string{"input"}
	case "dispatch":
		fields = []string{"config", "input", "journal"}
	}
	var output string
	for _, field := range fields {
		var value string
		if field == "dataset" {
			if json.Unmarshal(args[field], &value) != nil || value == "" {
				return "", errors.New("dataset must be a nonempty ID")
			}
		} else if json.Unmarshal(args[field], &value) != nil || !filepath.IsAbs(value) {
			return "", fmt.Errorf("%s must be an absolute path", field)
		}
		if field == "output" {
			output = value
		} else {
			argv = append(argv, "--"+field, value)
		}
	}
	if action == "sync" || action == "clean" {
		if raw, ok := args["dry_run"]; ok {
			var dry bool
			if json.Unmarshal(raw, &dry) != nil {
				return "", errors.New("dry_run must be a boolean")
			}
			if dry {
				argv = append(argv, "--dry-run")
			}
		}
		if raw, ok := args["timeout_sec"]; ok {
			var seconds int
			if json.Unmarshal(raw, &seconds) != nil || seconds < 1 || seconds > 604800 {
				return "", errors.New("timeout_sec must be an integer in 1..604800")
			}
			argv = append(argv, fmt.Sprintf("--timeout=%ds", seconds))
		}
	}
	if action == "dispatch" {
		if raw, ok := args["wait_timeout_sec"]; ok {
			var seconds int
			if json.Unmarshal(raw, &seconds) != nil || seconds < 0 || seconds > 604800 {
				return "", errors.New("wait_timeout_sec must be an integer in 0..604800")
			}
			argv = append(argv, fmt.Sprintf("--wait=%ds", seconds))
		}
		if raw, ok := args["recover"]; ok {
			var recover bool
			if json.Unmarshal(raw, &recover) != nil {
				return "", errors.New("recover must be a boolean")
			}
			if recover {
				argv = append(argv, "--recover")
			}
		}
		if raw, ok := args["move"]; ok {
			var move string
			if json.Unmarshal(raw, &move) != nil || move == "" {
				return "", errors.New("move must be a nonempty TASK=MACHINE string")
			}
			argv = append(argv, "--move="+move)
		}
	}
	var buf bytes.Buffer
	if err := poolCLI(argv, &buf); err != nil {
		return "", fmt.Errorf("%w\n%s", err, buf.String())
	}
	if output != "" {
		if err := atomicBytes(output, buf.Bytes()); err != nil {
			return "", err
		}
	}
	return buf.String(), nil
}
