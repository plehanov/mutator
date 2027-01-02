//go:build linux

package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

func poolSyncCLI(action string, args []string, out io.Writer) error {
	f := flag.NewFlagSet("pool "+action, flag.ContinueOnError)
	f.SetOutput(out)
	configPath := f.String("config", "", "pool access configuration")
	workloadPath := f.String("workload", "", "explicit tasks whose inputs are deployed")
	source := f.String("source", "", "absolute local input directory (sync only)")
	dataset := f.String("dataset", "", "owner ID of the managed deployment")
	dry := f.Bool("dry-run", false, "inspect without changing the deployed source")
	timeout := f.Duration("timeout", 10*time.Minute, "total synchronization deadline")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *configPath == "" || !domain.SafeID(*dataset) || *timeout <= 0 ||
		(action == "sync" && (!filepath.IsAbs(*source) || *workloadPath == "")) ||
		(action == "clean" && (*source != "" || *workloadPath != "")) {
		return errors.New("sync requires --config --workload --source ABS --dataset ID; clean requires --config --dataset ID")
	}
	var config poolAccessConfig
	if err := decodeFile(*configPath, &config); err != nil {
		return err
	}
	if _, err := validatePoolAccess(config); err != nil {
		return err
	}
	var workload struct {
		Version int               `json:"version"`
		Tasks   []domain.PoolTask `json:"tasks"`
	}
	if action == "sync" {
		if err := decodeFile(*workloadPath, &workload); err != nil {
			return err
		}
		if workload.Version != 1 || len(workload.Tasks) == 0 {
			return errors.New("sync requires explicit version=1 workload")
		}
		// Validate the full local selection before touching any stand.
		all := append([]string{}, config.Include...)
		for _, task := range workload.Tasks {
			if !domain.SafeID(task.ID) {
				return errors.New("invalid workload task ID")
			}
			all = append(all, task.Inputs...)
		}
		if _, err := infrastructure.CollectPoolDeployment(*source, *dataset, all, config.Exclude); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	type nodeResult struct {
		ID string `json:"id"`
		infrastructure.PoolSyncResult
		Error string `json:"error,omitempty"`
	}
	results := []nodeResult{}
	failed := false
	for _, m := range config.Machines {
		n := nodeResult{ID: m.ID}
		if m.Disabled {
			n.State = "disabled"
			results = append(results, n)
			continue
		}
		req := infrastructure.PoolSyncRequest{Version: 1, Action: "info", Source: m.Source,
			Workspace: m.Workspace, Dataset: *dataset, DryRun: *dry}
		if action == "sync" && m.SSH == "" {
			local, err := filepath.EvalSymlinks(*source)
			parent, parentErr := filepath.EvalSymlinks(filepath.Dir(m.Source))
			target := filepath.Join(parent, filepath.Base(m.Source))
			if err != nil || parentErr != nil || domain.Within(local, target) || domain.Within(target, local) {
				n.State, n.Error, failed = "error", "local input and destination must be disjoint; destination parent must exist", true
				results = append(results, n)
				continue
			}
		}
		result, err := callPoolDeployment(ctx, m, req, "")
		if err == nil && action == "sync" {
			include := append([]string{}, config.Include...)
			for _, task := range workload.Tasks {
				if m.ID == config.Reference || len(task.Platforms) == 0 || slices.Contains(task.Platforms, result.Platform) {
					include = append(include, task.Inputs...)
				}
			}
			req.Manifest, err = infrastructure.CollectPoolDeployment(*source, *dataset, include, config.Exclude)
			if err == nil {
				req.Manifest.Workspace = m.Workspace
				req.Action = "check"
				result, err = callPoolDeployment(ctx, m, req, "")
			}
			if err == nil && result.State == "needs_sync" && !*dry {
				req.Action = "sync"
				result, err = callPoolDeployment(ctx, m, req, *source)
			}
		} else if err == nil {
			req.Action = "clean"
			result, err = callPoolDeployment(ctx, m, req, "")
		}
		n.PoolSyncResult = result
		if err != nil {
			n.State, n.Error, failed = "error", err.Error(), true
		}
		results = append(results, n)
	}
	if err := json.NewEncoder(out).Encode(map[string]any{"version": 1, "dataset": *dataset, "machines": results}); err != nil {
		return err
	}
	if failed {
		return errors.New("one or more stands could not complete " + action + "; see per-machine results")
	}
	return nil
}

func callPoolDeployment(ctx context.Context, m poolAccess, req infrastructure.PoolSyncRequest, source string) (infrastructure.PoolSyncResult, error) {
	var result infrastructure.PoolSyncResult
	cmd := exec.CommandContext(ctx, m.Mutator, "pool", "__sync_pull")
	if m.SSH != "" {
		command := "exec '" + strings.ReplaceAll(m.Mutator, "'", "'\\''") + "' pool __sync_pull"
		cmd = exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=5",
			"-o", "StrictHostKeyChecking=yes", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-T", "--", m.SSH, command)
	}
	pipe, err := cmd.StdinPipe()
	if err != nil {
		return result, err
	}
	var response, diagnostic standProbeOutput
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &response, &diagnostic, time.Second
	if err := cmd.Start(); err != nil {
		pipe.Close()
		return result, err
	}
	var writeErr error
	if source != "" {
		writeErr = infrastructure.WritePoolDeployment(pipe, source, req)
	} else {
		writeErr = json.NewEncoder(pipe).Encode(req)
	}
	pipe.Close()
	waitErr := cmd.Wait()
	if waitErr != nil {
		return result, fmt.Errorf("%w: %s", waitErr, strings.TrimSpace(diagnostic.data.String()))
	}
	if writeErr != nil {
		return result, writeErr
	}
	if err := json.Unmarshal(response.data.Bytes(), &result); err != nil {
		return result, err
	}
	return result, nil
}

func poolSyncWorkerCLI(in io.Reader, out io.Writer) error {
	result, err := infrastructure.ReceivePoolDeployment(in, poolDeploymentGuard)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}

func poolDeploymentGuard(req infrastructure.PoolSyncRequest) (io.Closer, error) {
	c, err := loadConfig(filepath.Join(req.Workspace, "configs", "host.json"))
	if err != nil {
		return nil, err
	}
	b := infrastructure.Backend{}
	root, err := b.LockRoot()
	if err != nil {
		return nil, err
	}
	// Hold the same lock as the runner, rather than relying on a stale PID
	// or a status snapshot that could race a new runner start.
	lease, err := b.AcquireLock(filepath.Join(root, "runner.lock"))
	if err != nil {
		return nil, fmt.Errorf("deployment requires an idle runner: %w", err)
	}
	if err := poolDeploymentIdle(c.StateDir); err != nil {
		lease.Close()
		return nil, err
	}
	return lease, nil
}

func poolDeploymentIdle(stateDir string) error {
	state, err := loadState(stateDir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if state != nil {
		for _, e := range state.Entries {
			if !domain.Terminal(e.Status) {
				return errors.New("deployment refused: workspace has unfinished jobs")
			}
		}
	}
	// A published or admitted batch can exist before the runner has loaded it.
	batches := filepath.Join(stateDir, "batches")
	entries, err := os.ReadDir(batches)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	var paths []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			paths = append(paths, filepath.Join(batches, entry.Name()))
		}
	}
	attempts := filepath.Join(stateDir, "pool", "attempts")
	entries, err = os.ReadDir(attempts)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		admission := filepath.Join(attempts, entry.Name(), "admission.json")
		if _, err := os.Lstat(admission); err == nil {
			paths = append(paths, admission)
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	for _, path := range paths {
		var manifest BatchManifest
		if err := decodeFile(path, &manifest); err != nil {
			return err
		}
		if manifest.Version != 1 || !domain.SafeID(manifest.ID) || len(manifest.Jobs) == 0 {
			return errors.New("deployment refused: malformed batch or admission")
		}
		for _, job := range manifest.Jobs {
			if err := validateJob(job); err != nil {
				return err
			}
			if state == nil || state.Entries[job.ID] == nil || !domain.Terminal(state.Entries[job.ID].Status) {
				return errors.New("deployment refused: workspace has pending admissions or batches")
			}
		}
	}
	jobs, err := os.ReadDir(filepath.Join(stateDir, "jobs"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, job := range jobs {
		if !job.IsDir() && strings.HasSuffix(job.Name(), ".json") {
			id := strings.TrimSuffix(job.Name(), ".json")
			if state == nil || state.Entries[id] == nil || !domain.Terminal(state.Entries[id].Status) {
				return errors.New("deployment refused: workspace has pending jobs")
			}
		}
	}
	return nil
}
