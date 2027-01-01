//go:build linux

package infrastructure

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/plehanov/mutator/internal/domain"
)

type PoolProbeRequest struct {
	Version       int                 `json:"version"`
	Source        string              `json:"source"`
	Workspace     string              `json:"workspace"`
	Include       []string            `json:"include"`
	Exclude       []string            `json:"exclude,omitempty"`
	ToolchainID   string              `json:"toolchain_id"`
	Tools         []string            `json:"tools"`
	TaskInputs    map[string][]string `json:"task_inputs,omitempty"`
	TaskPlatforms map[string][]string `json:"task_platforms,omitempty"`
}

func ProbePoolNode(req PoolProbeRequest, version string) (domain.PoolNode, error) {
	var node domain.PoolNode
	if req.Version != 1 || !filepath.IsAbs(req.Source) || !filepath.IsAbs(req.Workspace) ||
		len(req.Include) == 0 || !domain.SafeID(req.ToolchainID) || len(req.Tools) == 0 {
		return node, errors.New("probe requires absolute paths, include files, toolchain_id and tool aliases")
	}
	for _, name := range append(append([]string{}, req.Include...), req.Exclude...) {
		if !domain.MutationRelativePath(name) {
			return node, fmt.Errorf("unsafe snapshot path: %q", name)
		}
	}
	source, err := filepath.EvalSymlinks(req.Source)
	if err != nil {
		return node, err
	}
	snapshot, err := mutationCollect(domain.MutationPlan{Source: source, Include: req.Include, Exclude: req.Exclude})
	if err != nil {
		return node, err
	}
	cfg, err := loadConfig(filepath.Join(req.Workspace, "configs", "host.json"))
	if err != nil {
		return node, err
	}
	tools := make(map[string]string, len(req.Tools))
	for _, alias := range req.Tools {
		name, ok := cfg.Tools.Executables[alias]
		if !ok {
			return node, fmt.Errorf("unknown tool alias: %s", alias)
		}
		tools[alias], err = mutationToolHash(name)
		if err != nil {
			return node, err
		}
	}
	snapshotData, err := json.Marshal(snapshot)
	if err != nil {
		return node, err
	}
	exe, err := os.Executable()
	if err != nil {
		return node, err
	}
	runner, err := mutationToolHash(exe)
	if err != nil {
		return node, err
	}
	node.Platform, node.RunnerVersion = runtime.GOOS+"/"+runtime.GOARCH, version
	if len(req.TaskInputs) != 0 {
		node.TaskSnapshots = make(map[string]string, len(req.TaskInputs))
		node.TaskErrors = map[string]string{}
		for id, inputs := range req.TaskInputs {
			if !domain.SafeID(id) || len(inputs) == 0 || len(inputs) > 256 {
				return node, fmt.Errorf("invalid pool task inputs for %q", id)
			}
			if platforms := req.TaskPlatforms[id]; len(platforms) != 0 && !slices.Contains(platforms, node.Platform) {
				continue
			}
			for _, name := range inputs {
				if !domain.MutationRelativePath(name) || mutationExcluded(name, req.Exclude) {
					return node, fmt.Errorf("unsafe or excluded task input %q of %s", name, id)
				}
			}
			taskFiles, err := mutationCollect(domain.MutationPlan{Source: source, Include: append(append([]string{}, req.Include...), inputs...), Exclude: req.Exclude})
			if err != nil {
				node.TaskErrors[id] = err.Error()
				continue
			}
			data, err := json.Marshal(taskFiles)
			if err != nil {
				return node, err
			}
			node.TaskSnapshots[id] = mutationHash(data)
		}
		if len(node.TaskErrors) == 0 {
			node.TaskErrors = nil
		}
	}
	toolData, err := json.Marshal(struct {
		Version, Platform, ID, Runner string
		Tools                         map[string]string
	}{version, node.Platform, req.ToolchainID, runner, tools})
	if err != nil {
		return node, err
	}
	cores, err := discoverCores()
	if err != nil {
		return node, err
	}
	host, err := sampleHost(domain.HostSample{})
	if err != nil {
		return node, err
	}
	node.SnapshotKey, node.ToolchainKey = mutationHash(snapshotData), mutationHash(toolData)
	node.Cores = max(0, len(cores)-cfg.ReserveCores)
	node.MemoryMiB = max(0, min(cfg.MemoryMiB, host.AvailableMiB-cfg.SystemReserveMiB))
	node.MaxParallel = cfg.MaxParallel
	node.Online = true
	return node, nil
}
