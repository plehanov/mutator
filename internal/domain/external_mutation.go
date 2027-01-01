package domain

import (
	"errors"
	"fmt"
)

// ExternalMutationPlan подключает существующий движок через явный JSON-протокол.
type ExternalMutationPlan struct {
	Version       int               `json:"version"`
	Command       []string          `json:"command"`
	Dir           string            `json:"dir"`
	SourcePolicy  string            `json:"source_policy"`
	WorkspaceMode string            `json:"workspace_mode,omitempty"`
	Locks         []string          `json:"locks,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	Resources     MutationResources `json:"resources"`
}

type ExternalMutationItem struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

type ExternalEngineResult struct {
	Version int                    `json:"version"`
	Control string                 `json:"control"`
	Results []ExternalMutationItem `json:"results"`
}

type ExternalMutationReport struct {
	Version    int                    `json:"version"`
	Complete   bool                   `json:"complete"`
	Success    bool                   `json:"success"`
	EngineExit int                    `json:"engine_exit"`
	Reason     string                 `json:"reason,omitempty"`
	Selected   []string               `json:"selected"`
	Counts     map[string]int64       `json:"counts"`
	Results    []ExternalMutationItem `json:"results"`
}

func ValidateExternalSelection(selected []string) error {
	if len(selected) == 0 {
		return errors.New("explicit nonempty mutant selection is required")
	}
	seen := map[string]bool{}
	for _, id := range selected {
		if !SafeID(id) || id == "M0" || seen[id] {
			return fmt.Errorf("unknown-format, reserved or duplicate mutant ID: %q", id)
		}
		seen[id] = true
	}
	return nil
}

func ValidateExternalMutationPlan(p ExternalMutationPlan, selected []string) error {
	if p.Version != 1 || p.Dir == "" || p.SourcePolicy != "engine_managed" {
		return errors.New("external plan requires version=1, dir and source_policy=engine_managed; engine owns safe source copies")
	}
	if err := ValidateExternalSelection(selected); err != nil {
		return err
	}
	r := p.Resources
	return ValidateJob(Job{Version: 1, ID: "external-mutants", Profile: "external-mutation-v1",
		Command: p.Command, Dir: "/", Env: p.Env, WorkspaceMode: p.WorkspaceMode, Locks: p.Locks,
		Cores: r.Cores, Threads: r.Threads, MemoryMiB: r.MemoryMiB, Pids: r.Pids, TimeoutSec: r.TimeoutSec})
}

// InterpretExternalMutation не превращает отсутствие результата или сбой процесса в поимку.
func InterpretExternalMutation(selected []string, result ExternalEngineResult, exit int) (ExternalMutationReport, error) {
	report := ExternalMutationReport{Version: 1, EngineExit: exit, Selected: selected,
		Counts: map[string]int64{}, Results: []ExternalMutationItem{}}
	if err := ValidateExternalSelection(selected); err != nil {
		return report, err
	}
	if result.Version != 1 || (exit != 0 && exit != 1) {
		return report, errors.New("engine requires result version=1 and exit code 0 or 1; signals and other exits are infrastructure errors")
	}
	if result.Control == "failed" {
		if len(result.Results) != 0 {
			return report, errors.New("failed control must not have executed mutant results")
		}
		report.Counts["control_failed"] = 1
		report.Counts["blocked"] = int64(len(selected))
		for _, id := range selected {
			report.Results = append(report.Results, ExternalMutationItem{ID: id, Status: "blocked", Reason: "control failed"})
		}
		report.Complete = true
		return report, nil
	}
	if result.Control != "passed" {
		return report, errors.New("engine must explicitly report control passed or failed")
	}
	expected := map[string]bool{}
	for _, id := range selected {
		expected[id] = true
	}
	seen := map[string]ExternalMutationItem{}
	success := true
	for _, item := range result.Results {
		if !expected[item.ID] {
			return report, fmt.Errorf("engine reported an unrequested mutant: %s", item.ID)
		}
		if _, duplicate := seen[item.ID]; duplicate {
			return report, fmt.Errorf("engine reported duplicate mutant: %s", item.ID)
		}
		switch item.Status {
		case "killed", "equivalent":
		case "survived", "build_error", "test_error", "infrastructure_error", "timed_out", "oom":
			success = false
		default:
			return report, fmt.Errorf("unknown engine status: %s", item.Status)
		}
		seen[item.ID] = item
	}
	if len(seen) != len(selected) {
		return report, errors.New("engine result does not cover the exact requested selection")
	}
	if exit == 1 && success {
		return report, errors.New("engine exit 1 contradicts an entirely successful result")
	}
	report.Counts["baseline_clean"] = 1
	for _, id := range selected {
		item := seen[id]
		report.Results = append(report.Results, item)
		report.Counts[item.Status]++
	}
	report.Complete, report.Success = true, success
	return report, nil
}
