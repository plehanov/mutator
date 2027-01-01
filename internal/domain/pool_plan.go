package domain

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
)

type PoolPlanningInput struct {
	Version       int               `json:"version"`
	SnapshotKey   string            `json:"snapshot_key"`
	ToolchainKey  string            `json:"toolchain_key"`
	RunnerVersion string            `json:"runner_version,omitempty"`
	TaskSnapshots map[string]string `json:"task_snapshots,omitempty"`
	Machines      []PoolNode        `json:"machines"`
	Tasks         []PoolTask        `json:"tasks"`
}

type PoolNode struct {
	ID             string             `json:"id"`
	Online         bool               `json:"online"`
	SnapshotKey    string             `json:"snapshot_key"`
	ToolchainKey   string             `json:"toolchain_key"`
	Platform       string             `json:"platform,omitempty"`
	RunnerVersion  string             `json:"runner_version,omitempty"`
	Cores          int                `json:"cores"`
	MemoryMiB      int64              `json:"memory_mib"`
	MaxParallel    int                `json:"max_parallel"`
	ProfileSeconds map[string]float64 `json:"profile_seconds,omitempty"`
	TaskSnapshots  map[string]string  `json:"task_snapshots,omitempty"`
	TaskErrors     map[string]string  `json:"task_errors,omitempty"`
	ProbeError     string             `json:"probe_error,omitempty"`
}

type PoolTask struct {
	ID          string   `json:"id"`
	Profile     string   `json:"profile"`
	Cores       int      `json:"cores"`
	MemoryMiB   int64    `json:"memory_mib"`
	EstimateSec float64  `json:"estimate_sec"`
	DependsOn   []string `json:"depends_on,omitempty"`
	Platforms   []string `json:"platforms,omitempty"`
	Inputs      []string `json:"inputs,omitempty"`
}

// PoolTaskCompatible checks snapshot and execution compatibility, independently of capacity.
func PoolTaskCompatible(input PoolPlanningInput, node PoolNode, task PoolTask) bool {
	if !node.Online || !strings.EqualFold(node.SnapshotKey, input.SnapshotKey) {
		return false
	}
	if len(task.Inputs) != 0 {
		reference := input.TaskSnapshots[task.ID]
		observed := node.TaskSnapshots[task.ID]
		if !validPoolDigest(reference) || !strings.EqualFold(observed, reference) ||
			node.RunnerVersion != input.RunnerVersion || input.RunnerVersion == "" {
			return false
		}
	}
	if len(task.Platforms) == 0 {
		return strings.EqualFold(node.ToolchainKey, input.ToolchainKey)
	}
	return input.RunnerVersion != "" && node.RunnerVersion == input.RunnerVersion &&
		slices.Contains(task.Platforms, node.Platform) && validPoolDigest(node.ToolchainKey)
}

type PoolAssignment struct {
	Task         string  `json:"task"`
	Machine      string  `json:"machine"`
	EstimateSec  float64 `json:"estimate_sec"`
	EstimateFrom string  `json:"estimate_from"`
	Score        float64 `json:"score"`
}

type PoolPlanningIssue struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type PoolPlanningResult struct {
	Version      int                 `json:"version"`
	Ready        bool                `json:"ready"`
	Assignments  []PoolAssignment    `json:"assignments"`
	Skipped      []PoolPlanningIssue `json:"skipped_machines"`
	Unassigned   []PoolPlanningIssue `json:"unassigned"`
	MachineScore map[string]float64  `json:"machine_score"`
}

func validPoolDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validPoolEstimate(seconds float64) bool {
	return seconds >= .001 && seconds <= 365*86400
}

// PlanPool assigns tasks to compatible nodes without submitting anything.
// Scores are normalized workload estimates, not start or completion deadlines.
func PlanPool(input PoolPlanningInput) (PoolPlanningResult, error) {
	result := PoolPlanningResult{Version: 1, Assignments: []PoolAssignment{}, Skipped: []PoolPlanningIssue{},
		Unassigned: []PoolPlanningIssue{}, MachineScore: map[string]float64{}}
	if input.Version != 1 || !validPoolDigest(input.SnapshotKey) || !validPoolDigest(input.ToolchainKey) ||
		len(input.Machines) == 0 || len(input.Machines) > 256 || len(input.Tasks) == 0 || len(input.Tasks) > 10000 {
		return result, errors.New("pool requires version=1, SHA256 input/toolchain keys, 1..256 machines and 1..10000 explicit tasks")
	}
	if _, err := poolTaskOrder(input.Tasks); err != nil {
		return result, err
	}
	for _, task := range input.Tasks {
		if len(task.Inputs) != 0 && !validPoolDigest(input.TaskSnapshots[task.ID]) {
			return result, fmt.Errorf("missing reference input snapshot for pool task %s", task.ID)
		}
	}
	nodes := make([]PoolNode, 0, len(input.Machines))
	seen := map[string]bool{}
	for _, n := range input.Machines {
		if !SafeID(n.ID) || seen[n.ID] {
			return result, fmt.Errorf("invalid or duplicate machine ID: %q", n.ID)
		}
		seen[n.ID] = true
		switch {
		case !n.Online:
			reason := "offline"
			if n.ProbeError != "" {
				reason = n.ProbeError
			}
			result.Skipped = append(result.Skipped, PoolPlanningIssue{n.ID, reason})
		case !strings.EqualFold(n.SnapshotKey, input.SnapshotKey):
			result.Skipped = append(result.Skipped, PoolPlanningIssue{n.ID, "source snapshot mismatch"})
		case !slices.ContainsFunc(input.Tasks, func(task PoolTask) bool { return PoolTaskCompatible(input, n, task) }):
			result.Skipped = append(result.Skipped, PoolPlanningIssue{n.ID, "no compatible tasks or matching inputs"})
		default:
			if n.Cores < 1 || n.MemoryMiB < 16 || n.MaxParallel < 1 {
				result.Skipped = append(result.Skipped, PoolPlanningIssue{n.ID, "no available resource budget"})
				continue
			}
			for profile, seconds := range n.ProfileSeconds {
				if !SafeID(profile) || !validPoolEstimate(seconds) {
					return result, fmt.Errorf("invalid profile estimate for machine %s", n.ID)
				}
			}
			nodes = append(nodes, n)
			result.MachineScore[n.ID] = 0
		}
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	order, err := poolTaskOrder(input.Tasks)
	if err != nil {
		return result, err
	}
	finish := make(map[string]float64, len(input.Tasks))
	for _, i := range order {
		task := input.Tasks[i]
		ready := 0.0
		for _, dep := range task.DependsOn {
			at, ok := finish[dep]
			if !ok {
				ready = math.Inf(1)
				break
			}
			ready = max(ready, at)
		}
		if math.IsInf(ready, 1) {
			result.Unassigned = append(result.Unassigned, PoolPlanningIssue{task.ID, "dependency not assigned"})
			continue
		}
		var best PoolAssignment
		for _, n := range nodes {
			if !PoolTaskCompatible(input, n, task) || task.Cores > n.Cores || task.MemoryMiB > n.MemoryMiB {
				continue
			}
			duration, from := task.EstimateSec, "task"
			if value, ok := n.ProfileSeconds[task.Profile]; ok {
				duration, from = value, "machine_profile"
			}
			weight := max(float64(task.Cores)/float64(n.Cores), float64(task.MemoryMiB)/float64(n.MemoryMiB), 1/float64(n.MaxParallel))
			score := max(result.MachineScore[n.ID], ready) + duration*weight
			if best.Machine == "" || score < best.Score {
				best = PoolAssignment{task.ID, n.ID, duration, from, score}
			}
		}
		if best.Machine == "" {
			result.Unassigned = append(result.Unassigned, PoolPlanningIssue{task.ID, "no compatible online machine fits task resources"})
			continue
		}
		finish[task.ID], result.MachineScore[best.Machine] = best.Score, best.Score
		result.Assignments = append(result.Assignments, best)
	}
	result.Ready = len(result.Unassigned) == 0
	return result, nil
}

func poolTaskOrder(tasks []PoolTask) ([]int, error) {
	indices := make(map[string]int, len(tasks))
	for i, t := range tasks {
		if _, ok := indices[t.ID]; ok || !SafeID(t.ID) || !SafeID(t.Profile) || t.Cores < 1 || t.MemoryMiB < 16 || !validPoolEstimate(t.EstimateSec) {
			return nil, fmt.Errorf("invalid or duplicate pool task: %q", t.ID)
		}
		seenPlatforms := map[string]bool{}
		for _, platform := range t.Platforms {
			arch, linux := strings.CutPrefix(platform, "linux/")
			if !linux || !SafeID(arch) || arch != strings.ToLower(arch) || seenPlatforms[platform] {
				return nil, fmt.Errorf("invalid or duplicate platform %q of %s", platform, t.ID)
			}
			seenPlatforms[platform] = true
		}
		if len(t.Inputs) > 256 {
			return nil, fmt.Errorf("too many inputs for pool task %s", t.ID)
		}
		seenInputs := map[string]bool{}
		for _, input := range t.Inputs {
			if !MutationRelativePath(input) || seenInputs[input] {
				return nil, fmt.Errorf("invalid or duplicate input %q of %s", input, t.ID)
			}
			seenInputs[input] = true
		}
		indices[t.ID] = i
	}
	dependents := make([][]int, len(tasks))
	remaining := make([]int, len(tasks))
	order := make([]int, 0, len(tasks))
	for i, t := range tasks {
		seen := map[int]bool{}
		for _, dep := range t.DependsOn {
			j, ok := indices[dep]
			if !ok || i == j || seen[j] {
				return nil, fmt.Errorf("invalid dependency %q of %s", dep, t.ID)
			}
			seen[j] = true
			dependents[j] = append(dependents[j], i)
			remaining[i]++
		}
		if remaining[i] == 0 {
			order = append(order, i)
		}
	}
	for cursor := 0; cursor < len(order); cursor++ {
		for _, next := range dependents[order[cursor]] {
			remaining[next]--
			if remaining[next] == 0 {
				order = append(order, next)
			}
		}
	}
	if len(order) != len(tasks) {
		return nil, errors.New("pool task dependency cycle")
	}
	rank := make([]float64, len(tasks))
	for i := len(order) - 1; i >= 0; i-- {
		id := order[i]
		for _, next := range dependents[id] {
			rank[id] = max(rank[id], rank[next])
		}
		rank[id] += tasks[id].EstimateSec
	}
	sort.SliceStable(order, func(i, j int) bool { return rank[order[i]] > rank[order[j]] })
	return order, nil
}
