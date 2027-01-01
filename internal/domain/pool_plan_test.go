package domain

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestPoolBalancesOnlyCompatibleMachines(t *testing.T) {
	snapshot, toolchain := strings.Repeat("a", 64), strings.Repeat("b", 64)
	machine := PoolNode{ID: "local", Online: true, SnapshotKey: snapshot, ToolchainKey: toolchain, Cores: 2, MemoryMiB: 4096, MaxParallel: 2}
	server, offline, stale := machine, machine, machine
	server.ID, server.Cores, server.MaxParallel = "server", 8, 8
	server.ProfileSeconds = map[string]float64{"unit": 5}
	offline.ID, offline.Online = "offline", false
	stale.ID, stale.SnapshotKey = "stale", toolchain
	input := PoolPlanningInput{Version: 1, SnapshotKey: snapshot, ToolchainKey: toolchain, Machines: []PoolNode{server, stale, offline, machine}}
	for i := range 24 {
		input.Tasks = append(input.Tasks, PoolTask{ID: fmt.Sprintf("job-%02d", i), Profile: "unit", Cores: 1, MemoryMiB: 64, EstimateSec: 10})
	}
	r, err := PlanPool(input)
	if err != nil || !r.Ready || len(r.Assignments) != 24 || len(r.Skipped) != 2 {
		t.Fatal(r, err)
	}
	assigned := map[string]int{}
	for _, task := range r.Assignments {
		assigned[task.Machine]++
	}
	if assigned["server"] <= assigned["local"] || assigned["local"] == 0 || len(assigned) != 2 {
		t.Fatal(assigned)
	}
	slices.Reverse(input.Machines)
	second, err := PlanPool(input)
	if err != nil || !slices.Equal(r.Assignments, second.Assignments) {
		t.Fatal(second, err)
	}
}

func TestPoolRespectsCapacityDependenciesAndCycles(t *testing.T) {
	key := strings.Repeat("a", 64)
	input := PoolPlanningInput{Version: 1, SnapshotKey: key, ToolchainKey: key,
		Machines: []PoolNode{{ID: "local", Online: true, SnapshotKey: key, ToolchainKey: key, Cores: 2, MemoryMiB: 64, MaxParallel: 2}},
		Tasks: []PoolTask{
			{ID: "after", Profile: "unit", Cores: 1, MemoryMiB: 16, EstimateSec: 3, DependsOn: []string{"heavy"}},
			{ID: "heavy", Profile: "unit", Cores: 1, MemoryMiB: 128, EstimateSec: 3},
			{ID: "lighter", Profile: "unit", Cores: 1, MemoryMiB: 16, EstimateSec: 3},
		},
	}
	r, err := PlanPool(input)
	if err != nil || r.Ready || len(r.Assignments) != 1 || r.Assignments[0].Task != "lighter" ||
		len(r.Unassigned) != 2 || r.Unassigned[1].Reason != "dependency not assigned" {
		t.Fatal(r, err)
	}
	input.Tasks[1].DependsOn = []string{"after"}
	if _, err := PlanPool(input); err == nil {
		t.Fatal("cycle accepted")
	}
}
func TestPoolPlacesExplicitPlatformsWithoutRelaxingStrictTasks(t *testing.T) {
	snapshot, amd, arm := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	input := PoolPlanningInput{Version: 1, SnapshotKey: snapshot, ToolchainKey: amd, RunnerVersion: "fixture",
		Machines: []PoolNode{
			{ID: "stand", Online: true, SnapshotKey: snapshot, ToolchainKey: amd, Platform: "linux/amd64", RunnerVersion: "fixture", Cores: 2, MemoryMiB: 1024, MaxParallel: 1},
			{ID: "mac", Online: true, SnapshotKey: snapshot, ToolchainKey: arm, Platform: "linux/arm64", RunnerVersion: "fixture", Cores: 2, MemoryMiB: 1024, MaxParallel: 1},
		}, Tasks: []PoolTask{
			{ID: "strict", Profile: "go", Cores: 1, MemoryMiB: 64, EstimateSec: 10},
			{ID: "portable", Profile: "go", Cores: 1, MemoryMiB: 64, EstimateSec: 10, Platforms: []string{"linux/amd64", "linux/arm64"}},
		}}
	plan, err := PlanPool(input)
	if err != nil || !plan.Ready || len(plan.Assignments) != 2 || plan.Assignments[0].Machine != "stand" || plan.Assignments[1].Machine != "mac" {
		t.Fatal(plan, err)
	}
	input.Machines[1].RunnerVersion = "other"
	plan, err = PlanPool(input)
	if err != nil || !plan.Ready || len(plan.Skipped) != 1 || plan.Assignments[1].Machine != "stand" {
		t.Fatal(plan, err)
	}
	input.Tasks[1].Platforms = []string{"darwin/arm64"}
	if _, err := PlanPool(input); err == nil {
		t.Fatal("invalid platform was accepted")
	}
}

func TestPoolTaskInputsOnlyPermitMatchingVerifiedSources(t *testing.T) {
	common, amd, arm, sources := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64), strings.Repeat("d", 64)
	input := PoolPlanningInput{Version: 1, SnapshotKey: common, ToolchainKey: amd, RunnerVersion: "fixture",
		TaskSnapshots: map[string]string{"amd-only": sources},
		Machines: []PoolNode{
			{ID: "amd", Online: true, SnapshotKey: common, ToolchainKey: amd, Platform: "linux/amd64", RunnerVersion: "fixture",
				TaskSnapshots: map[string]string{"amd-only": sources}, Cores: 2, MemoryMiB: 1024, MaxParallel: 1},
			{ID: "arm", Online: true, SnapshotKey: common, ToolchainKey: arm, Platform: "linux/arm64", RunnerVersion: "fixture",
				Cores: 8, MemoryMiB: 4096, MaxParallel: 2},
		},
		Tasks: []PoolTask{{ID: "amd-only", Profile: "go", Cores: 1, MemoryMiB: 64, EstimateSec: 10,
			Platforms: []string{"linux/amd64"}, Inputs: []string{"tests/private"}},
			{ID: "portable", Profile: "go", Cores: 1, MemoryMiB: 64, EstimateSec: 10,
				Platforms: []string{"linux/amd64", "linux/arm64"}}}}
	plan, err := PlanPool(input)
	if err != nil || !plan.Ready || len(plan.Assignments) != 2 ||
		plan.Assignments[0].Machine != "amd" || plan.Assignments[1].Machine != "arm" {
		t.Fatal(plan, err)
	}
	input.Tasks[0].Platforms = []string{"linux/amd64", "linux/arm64"}
	if PoolTaskCompatible(input, input.Machines[1], input.Tasks[0]) {
		t.Fatal("arm accepted without task inputs")
	}
	input.Machines[0].TaskSnapshots["amd-only"] = strings.Repeat("e", 64)
	plan, err = PlanPool(input)
	if err != nil || plan.Ready || len(plan.Unassigned) != 1 || plan.Unassigned[0].ID != "amd-only" {
		t.Fatal(plan, err)
	}
	delete(input.TaskSnapshots, "amd-only")
	if _, err := PlanPool(input); err == nil {
		t.Fatal("missing reference task snapshot accepted")
	}
	input.TaskSnapshots["amd-only"] = sources
	input.Tasks[0].Inputs = []string{"../escape"}
	if _, err := PlanPool(input); err == nil {
		t.Fatal("unsafe task input accepted")
	}
}
