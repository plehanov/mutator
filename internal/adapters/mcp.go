//go:build linux

package adapters

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type mcpRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func serveMCP(in io.Reader, out io.Writer) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 4096), 16*1024*1024)
	enc := json.NewEncoder(out)
	for scanner.Scan() {
		var req mcpRequest
		if err := json.Unmarshal(scanner.Bytes(), &req); err != nil {
			if err := enc.Encode(map[string]any{"jsonrpc": "2.0", "id": nil,
				"error": map[string]any{"code": -32700, "message": "Parse error"}}); err != nil {
				return err
			}
			continue
		}
		if len(req.ID) == 0 {
			continue
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		var result any
		var err error
		switch req.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			if err = json.Unmarshal(req.Params, &p); err == nil {
				switch p.ProtocolVersion {
				case "2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25":
				default:
					p.ProtocolVersion = "2024-11-05"
				}
				result = map[string]any{"protocolVersion": p.ProtocolVersion,
					"capabilities": map[string]any{"tools": map[string]any{}},
					"serverInfo":   map[string]any{"name": "mutator", "version": version},
					"instructions": "Local trusted-workspace process runner. Validate before run. status returns dynamic ETA. run executes configured commands; obtain authorization."}
			}
		case "ping":
			result = map[string]any{}
		case "tools/list":
			result = map[string]any{"tools": mcpTools()}
		case "tools/call":
			var p struct {
				Name      string                     `json:"name"`
				Arguments map[string]json.RawMessage `json:"arguments"`
			}
			if err = json.Unmarshal(req.Params, &p); err == nil {
				text, callErr := callMCP(p.Name, p.Arguments)
				result = map[string]any{"content": []any{map[string]any{"type": "text", "text": text}}, "isError": callErr != nil}
				if callErr != nil {
					result = map[string]any{"content": []any{map[string]any{"type": "text", "text": callErr.Error()}}, "isError": true}
				}
			}
		default:
			reply["error"] = map[string]any{"code": -32601, "message": "Method not found"}
		}
		if err != nil {
			reply["error"] = map[string]any{"code": -32602, "message": err.Error()}
		} else if reply["error"] == nil {
			reply["result"] = result
		}
		if err := enc.Encode(reply); err != nil {
			return err
		}
	}
	return scanner.Err()
}

func mcpTools() []any {
	var out []any
	for _, spec := range []struct {
		name, description string
		fields            []string
		readOnly          bool
	}{
		{"mutator_pool_sync", "Deploy explicit local inputs to managed stand directories over SSH. Does not launch jobs.", []string{"config", "workload", "source", "dataset"}, false},
		{"mutator_pool_clean", "Remove an unchanged owned dataset from idle stands. Preserves workspace state and logs.", []string{"config", "dataset"}, false},
		{"mutator_pool_inventory", "Probe local and SSH workers and save the observed pool input. Does not launch jobs.", []string{"config", "workload", "output"}, false},
		{"mutator_pool_plan", "Preview worker assignments without launching jobs.", []string{"input"}, true},
		{"mutator_pool_dispatch", "Dispatch or reconcile trusted jobs over local or SSH workers using the same journal.", []string{"config", "input", "journal", "move"}, false},
		{"mutator_scenario", "Execute a complete scenario without agent polling; return one compact final summary, or detach and save it.", []string{"scenario"}, false},
		{"mutator_mutation_generate", "Propose comparison mutations in an explicit list of Go or Kotlin source files. Does not edit files or execute tests.", []string{"source", "profile", "kotlin_home"}, true},
		{"mutator_mutation_plan", "Propose explicit native mutation IDs from Git changes or supplied paths, with reasons and gaps. Optional coverage suggests a test order; no tests are executed.", []string{"plan", "base", "coverage"}, true},
		{"mutator_mutation_validate", "Check an explicit mutation selection, commands, snapshot inputs and exact anchors without executing tests.", []string{"plan", "mutants"}, true},
		{"mutator_mutation_prepare", "Prepare private source copies and an M0-gated scenario for an explicit comma-separated mutant selection; does not execute tests.", []string{"plan", "mutants", "coverage"}, false},
		{"mutator_mutation_report", "Save and return a mutation report, optionally comparing selected statuses with a previous report.", []string{"run", "baseline"}, false},
		{"mutator_mutation_external_validate", "Check an existing-engine bridge configuration and explicit selection without executing it.", []string{"config", "mutants"}, true},
		{"mutator_mutation_external_prepare", "Prepare an existing-engine bridge scenario in an existing workspace; does not execute checks.", []string{"config", "mutants"}, false},
		{"mutator_mutation_external_report", "Join an existing-engine result with the authoritative scheduler outcome and save a final report.", []string{"run"}, false},
		{"mutator_mutation_external_run", "Validate, prepare, execute and finalize one explicit external mutation selection; optionally detach with notification delivery.", []string{"config", "mutants", "notify"}, false},
		{"mutator_mutation_external_wait", "Wait locally for an existing external run and notification attempt without resubmitting checks.", []string{"run"}, false},
		{"mutator_mutation_external_notify", "Explicitly retry delivery of an existing completion event; never rerun checks.", []string{"run", "notify"}, false},
		{"mutator_validate", "Resolve a selection and validate tool paths without executing tests.", []string{"group", "test", "match", "exclude", "selection", "catalog", "tools", "batch"}, true},
		{"mutator_submit", "Queue a selected batch for the existing pool; does not launch a runner.", []string{"group", "test", "match", "exclude", "selection", "catalog", "tools", "batch", "job"}, false},
		{"mutator_run", "Start a background resource-controlled pool. Executes trusted workspace commands.", []string{"group", "test", "match", "exclude", "selection", "catalog", "tools", "batch", "heuristics"}, false},
		{"mutator_status", "Current progress, per-test results and dynamically recomputed ETA.", []string{"batch"}, true},
		{"mutator_report", "Current or final report.", []string{"batch"}, true},
		{"mutator_logs", "Read the last 8192 bytes of one task log.", []string{"id"}, true},
		{"mutator_heuristics", "Export portable scheduling hints without commands or environment.", nil, true},
		{"mutator_pause", "Pause admissions; running jobs continue.", nil, false},
		{"mutator_resume", "Resume admissions.", nil, false},
		{"mutator_cancel", "Cancel one queued or running job.", []string{"id"}, false},
	} {
		props := map[string]any{"workspace": map[string]any{"type": "string", "description": "Absolute trusted workspace directory"}}
		required := []string{"workspace"}
		for _, field := range spec.fields {
			props[field] = map[string]any{"type": "string"}
		}
		switch spec.name {
		case "mutator_pool_sync", "mutator_pool_clean":
			required = append(required, spec.fields...)
			props["dry_run"] = map[string]any{"type": "boolean"}
			props["timeout_sec"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 604800}
		case "mutator_pool_inventory", "mutator_pool_plan":
			required = append(required, spec.fields...)
		case "mutator_pool_dispatch":
			required = append(required, "config", "input", "journal")
			props["recover"] = map[string]any{"type": "boolean"}
			props["wait_timeout_sec"] = map[string]any{"type": "integer", "minimum": 0, "maximum": 604800}
		}
		if spec.name == "mutator_run" || spec.name == "mutator_submit" || spec.name == "mutator_validate" {
			props["all"] = map[string]any{"type": "boolean"}
		}
		if spec.name == "mutator_run" {
			props["delegate_self"] = map[string]any{"type": "boolean"}
		}
		if spec.name == "mutator_scenario" {
			props["detach"] = map[string]any{"type": "boolean"}
		}
		if spec.name == "mutator_mutation_plan" {
			props["changed"] = map[string]any{"type": "array", "minItems": 1, "items": map[string]any{"type": "string", "minLength": 1}}
		}
		if spec.name == "mutator_mutation_generate" {
			props["files"] = map[string]any{"type": "array", "minItems": 1, "maxItems": 64, "items": map[string]any{"type": "string", "minLength": 1}}
			props["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 10000}
			required = append(required, "source", "files")
		}
		if spec.name == "mutator_mutation_external_run" {
			props["detach"] = map[string]any{"type": "boolean"}
			props["no_notify"] = map[string]any{"type": "boolean"}
		}
		if spec.name == "mutator_mutation_external_run" || spec.name == "mutator_mutation_external_wait" {
			props["wait_timeout_sec"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 604800}
		}
		out = append(out, map[string]any{"name": spec.name, "description": spec.description,
			"inputSchema": map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false},
			"annotations": map[string]any{"readOnlyHint": spec.readOnly, "destructiveHint": !spec.readOnly,
				"openWorldHint": spec.name == "mutator_pool_inventory" || spec.name == "mutator_pool_dispatch" ||
					spec.name == "mutator_pool_sync" || spec.name == "mutator_pool_clean"}})
	}
	return out
}

func callMCP(name string, args map[string]json.RawMessage) (string, error) {
	var workspace string
	if err := json.Unmarshal(args["workspace"], &workspace); err != nil || !filepath.IsAbs(workspace) {
		return "", errors.New("workspace must be an absolute path")
	}
	if name == "mutator_mutation_generate" {
		return mutationGenerateMCP(args)
	}
	switch name {
	case "mutator_pool_inventory", "mutator_pool_plan", "mutator_pool_dispatch", "mutator_pool_sync", "mutator_pool_clean":
		return poolMCP(strings.TrimPrefix(name, "mutator_pool_"), args)
	}
	for _, action := range []string{"validate", "prepare", "report", "run", "wait", "notify"} {
		if name != "mutator_mutation_external_"+action {
			continue
		}
		argv := []string{action + "-external", "--workspace", workspace}
		for _, field := range []string{"config", "mutants", "run", "notify"} {
			if raw, exists := args[field]; exists {
				var value string
				if err := json.Unmarshal(raw, &value); err != nil {
					return "", fmt.Errorf("%s must be a string", field)
				}
				if field != "mutants" && !filepath.IsAbs(value) {
					return "", fmt.Errorf("%s must be an absolute path", field)
				}
				argv = append(argv, "--"+field, value)
			}
		}
		for _, field := range []string{"detach", "no_notify"} {
			if raw, exists := args[field]; exists {
				var enabled bool
				if err := json.Unmarshal(raw, &enabled); err != nil {
					return "", fmt.Errorf("%s must be a boolean", field)
				}
				if enabled {
					flagName := field
					if field == "no_notify" {
						flagName = "no-notify"
					}
					argv = append(argv, "--"+flagName)
				}
			}
		}
		if raw, exists := args["wait_timeout_sec"]; exists {
			var seconds int
			if err := json.Unmarshal(raw, &seconds); err != nil {
				return "", errors.New("wait_timeout_sec must be an integer")
			}
			argv = append(argv, "--wait-timeout-sec", fmt.Sprint(seconds))
		}
		var buf bytes.Buffer
		if err := externalMutationCLI(argv, &buf); err != nil {
			return "", fmt.Errorf("%w\n%s", err, buf.String())
		}
		return buf.String(), nil
	}
	for _, action := range []string{"plan", "validate", "prepare", "report"} {
		if name != "mutator_mutation_"+action {
			continue
		}
		argv := []string{action, "--workspace", workspace}
		for _, field := range []string{"plan", "mutants", "run", "baseline", "base", "coverage"} {
			if raw, exists := args[field]; exists {
				var value string
				if err := json.Unmarshal(raw, &value); err != nil {
					return "", fmt.Errorf("%s must be a string", field)
				}
				if field != "mutants" && field != "base" && !filepath.IsAbs(value) {
					return "", fmt.Errorf("%s must be an absolute path", field)
				}
				argv = append(argv, "--"+field, value)
			}
		}
		if raw, exists := args["changed"]; exists {
			var paths []string
			if action != "plan" || json.Unmarshal(raw, &paths) != nil || len(paths) == 0 {
				return "", errors.New("changed requires the planning tool and a nonempty array of paths")
			}
			for _, path := range paths {
				argv = append(argv, "--changed", path)
			}
		}
		var buf bytes.Buffer
		if err := mutationCLI(argv, &buf); err != nil {
			return "", fmt.Errorf("%w\n%s", err, buf.String())
		}
		return buf.String(), nil
	}
	action := ""
	for _, known := range []string{"scenario", "validate", "submit", "run", "status", "report", "heuristics", "logs", "pause", "resume", "cancel"} {
		if name == "mutator_"+known {
			action = known
		}
	}
	if action == "" {
		return "", errors.New("unknown tool")
	}
	argv := []string{action, "--workspace", workspace}
	for _, field := range []string{"scenario", "group", "test", "match", "exclude", "selection", "catalog", "tools", "batch", "job", "id", "heuristics"} {
		if raw, exists := args[field]; exists {
			var value string
			if err := json.Unmarshal(raw, &value); err != nil {
				return "", fmt.Errorf("%s must be a string", field)
			}
			argv = append(argv, "--"+field, value)
		}
	}
	if raw, exists := args["all"]; exists {
		var all bool
		if err := json.Unmarshal(raw, &all); err != nil {
			return "", err
		}
		if all {
			argv = append(argv, "--all")
		}
	}
	if raw, exists := args["delegate_self"]; exists {
		var enabled bool
		if err := json.Unmarshal(raw, &enabled); err != nil {
			return "", err
		}
		if enabled {
			argv = append(argv, "--delegate-self")
		}
	}
	if raw, exists := args["detach"]; exists {
		var enabled bool
		if err := json.Unmarshal(raw, &enabled); err != nil {
			return "", err
		}
		if enabled {
			argv = append(argv, "--detach")
		}
	}
	argv = append(argv, "--json")
	if action == "run" {
		argv = append(argv, "--quiet")
		c, err := loadConfig(filepath.Join(workspace, "configs", "host.json"))
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(c.StateDir, 0700); err != nil {
			return "", err
		}
		exe, err := os.Executable()
		if err != nil {
			return "", err
		}
		log, err := os.OpenFile(filepath.Join(c.StateDir, "runner.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			return "", err
		}
		defer log.Close()
		var raw struct {
			CgroupParent string `json:"cgroup_parent"`
		}
		configBytes, err := os.ReadFile(filepath.Join(workspace, "configs", "host.json"))
		if err != nil {
			return "", err
		}
		if err := json.Unmarshal(configBytes, &raw); err != nil {
			return "", err
		}
		cmd := exec.Command(exe, argv...)
		if raw.CgroupParent == "self" {
			// Отдельный сервис не делит cgroup с MCP-клиентом или текущими прогонами.
			unit := fmt.Sprintf("mutator-%d", time.Now().UnixNano())
			serviceArgs := []string{"--user", "--wait", "--pipe", "--collect", "--unit", unit, "--property=Delegate=yes", "--", exe}
			argv = append(argv, "--delegate-self")
			serviceArgs = append(serviceArgs, argv...)
			cmd = exec.Command("/usr/bin/systemd-run", serviceArgs...)
		}
		cmd.Stdout, cmd.Stderr = log, log
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return "", err
		}
		go func() { _ = cmd.Wait() }()
		return fmt.Sprintf(`{"pid":%d,"state":"starting","note":"Inspect mutator_status and runner.log; process creation is not admission confirmation"}`, cmd.Process.Pid), nil
	}
	var buf bytes.Buffer
	if err := CLI(argv, &buf); err != nil {
		if buf.Len() > 0 {
			return "", fmt.Errorf("%s\n%s", err, buf.String())
		}
		return "", err
	}
	return buf.String(), nil
}
