//go:build linux

package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

type poolAccessConfig struct {
	Version     int          `json:"version"`
	Reference   string       `json:"reference"`
	Include     []string     `json:"include"`
	Exclude     []string     `json:"exclude,omitempty"`
	ToolchainID string       `json:"toolchain_id"`
	Tools       []string     `json:"tools"`
	Machines    []poolAccess `json:"machines"`
}

type poolAccess struct {
	ID             string             `json:"id"`
	SSH            string             `json:"ssh,omitempty"`
	Source         string             `json:"source"`
	Workspace      string             `json:"workspace"`
	Mutator        string             `json:"mutator"`
	Disabled       bool               `json:"disabled,omitempty"`
	ProfileSeconds map[string]float64 `json:"profile_seconds,omitempty"`
}

func poolInventoryCLI(args []string, out io.Writer) error {
	f := flag.NewFlagSet("pool inventory", flag.ContinueOnError)
	f.SetOutput(out)
	configPath := f.String("config", "", "local and SSH stand access configuration")
	workloadPath := f.String("workload", "", "versioned explicit pool task list")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *configPath == "" || *workloadPath == "" {
		return errors.New("pool inventory requires --config and --workload")
	}
	var config poolAccessConfig
	if err := decodeFile(*configPath, &config); err != nil {
		return err
	}
	var workload struct {
		Version int               `json:"version"`
		Tasks   []domain.PoolTask `json:"tasks"`
	}
	if err := decodeFile(*workloadPath, &workload); err != nil {
		return err
	}
	if config.Version != 1 || workload.Version != 1 || len(config.Machines) == 0 || len(config.Machines) > 16 ||
		len(config.Include) == 0 || len(config.Tools) == 0 || !domain.SafeID(config.ToolchainID) || len(workload.Tasks) == 0 {
		return errors.New("inventory requires version=1, 1..16 stands, include, tools, toolchain_id and explicit tasks")
	}
	reference, err := validatePoolAccess(config)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	ref, err := probeStand(ctx, config, config.Machines[reference], workload.Tasks)
	if err != nil {
		return fmt.Errorf("reference stand %s: %w", config.Reference, err)
	}
	input := domain.PoolPlanningInput{Version: 1, SnapshotKey: ref.SnapshotKey, ToolchainKey: ref.ToolchainKey,
		RunnerVersion: ref.RunnerVersion, TaskSnapshots: ref.TaskSnapshots, Tasks: workload.Tasks}
	for _, task := range workload.Tasks {
		if len(task.Inputs) != 0 && ref.TaskSnapshots[task.ID] == "" {
			return fmt.Errorf("reference stand %s cannot verify inputs for %s: %s", config.Reference, task.ID, ref.TaskErrors[task.ID])
		}
	}
	for i, m := range config.Machines {
		node := ref
		switch {
		case m.Disabled:
			node = domain.PoolNode{ID: m.ID}
		case i != reference:
			node, err = probeStand(ctx, config, m, workload.Tasks)
			if err != nil {
				node = domain.PoolNode{ID: m.ID, ProbeError: err.Error()}
			}
		}
		input.Machines = append(input.Machines, node)
	}
	return json.NewEncoder(out).Encode(input)
}

func validatePoolAccess(config poolAccessConfig) (int, error) {
	if config.Version != 1 || len(config.Machines) == 0 || len(config.Machines) > 16 ||
		len(config.Include) == 0 || len(config.Tools) == 0 || !domain.SafeID(config.ToolchainID) {
		return -1, errors.New("invalid pool access configuration")
	}
	reference := -1
	ids := map[string]bool{}
	for i, m := range config.Machines {
		if !domain.SafeID(m.ID) || ids[m.ID] || (m.SSH != "" && !domain.SafeID(m.SSH)) ||
			!safePoolPath(m.Source) || !safePoolPath(m.Workspace) || !safePoolPath(m.Mutator) {
			return -1, fmt.Errorf("invalid stand %q: require unique IDs, SSH aliases and absolute paths", m.ID)
		}
		if m.ID == config.Reference && !m.Disabled {
			reference = i
		}
		ids[m.ID] = true
	}
	if reference < 0 {
		return -1, errors.New("reference must identify an enabled stand")
	}
	return reference, nil
}

func safePoolPath(s string) bool {
	return filepath.IsAbs(s) && !strings.ContainsAny(s, "\x00\r\n")
}

func probeStand(ctx context.Context, config poolAccessConfig, m poolAccess, tasks []domain.PoolTask) (domain.PoolNode, error) {
	var result domain.PoolNode
	if err := callStand(ctx, m, "__inspect", standProbeRequest(config, m, tasks), &result); err != nil {
		return result, err
	}
	result.ID = m.ID
	result.ProfileSeconds = m.ProfileSeconds
	return result, nil
}

func standProbeRequest(config poolAccessConfig, m poolAccess, tasks []domain.PoolTask) infrastructure.PoolProbeRequest {
	req := infrastructure.PoolProbeRequest{Version: 1, Source: m.Source, Workspace: m.Workspace, Include: config.Include,
		Exclude: config.Exclude, ToolchainID: config.ToolchainID, Tools: config.Tools}
	for _, task := range tasks {
		if len(task.Inputs) == 0 {
			continue
		}
		if req.TaskInputs == nil {
			req.TaskInputs = map[string][]string{}
			req.TaskPlatforms = map[string][]string{}
		}
		req.TaskInputs[task.ID] = task.Inputs
		if m.ID != config.Reference {
			req.TaskPlatforms[task.ID] = task.Platforms
		}
	}
	return req
}

func callStand(ctx context.Context, m poolAccess, operation string, req, result any) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, m.Mutator, "pool", operation)
	if m.SSH != "" {
		// All input paths other than the executable travel on stdin.
		command := "exec '" + strings.ReplaceAll(m.Mutator, "'", "'\\''") + "' pool " + operation
		cmd = exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5", "-o", "StrictHostKeyChecking=yes",
			"-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-T", "--", m.SSH, command)
	}
	cmd.Stdin = bytes.NewReader(payload)
	var response, diagnostic standProbeOutput
	cmd.Stdout, cmd.Stderr = &response, &diagnostic
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if err != nil {
		message := diagnostic.data.Bytes()
		if len(message) != 0 {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(message[:min(len(message), 1024)])))
		}
		return err
	}
	return json.Unmarshal(response.data.Bytes(), result)
}

type standProbeOutput struct{ data bytes.Buffer }

func (s *standProbeOutput) Write(p []byte) (int, error) {
	if len(p) > (2<<20)-s.data.Len() {
		return 0, errors.New("stand probe output exceeds 2 MiB")
	}
	return s.data.Write(p)
}

func poolProbeCLI(in io.Reader, out io.Writer) error {
	reader := &io.LimitedReader{R: in, N: (1 << 20) + 1}
	d := json.NewDecoder(reader)
	d.DisallowUnknownFields()
	var req infrastructure.PoolProbeRequest
	if err := d.Decode(&req); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF || reader.N == 0 {
		return errors.New("invalid or oversized stand probe request")
	}
	node, err := infrastructure.ProbePoolNode(req, version)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(node)
}
