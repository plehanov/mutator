package domain

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

func validateMutationBuildGraph(p MutationPlan, commandOK func([]string) bool) error {
	if len(p.BuildSteps) > 256 {
		return fmt.Errorf("mutation build graph may contain at most 256 steps")
	}
	all := make([]string, 0, len(p.BuildSteps))
	for id := range p.BuildSteps {
		all = append(all, id)
	}
	sort.Strings(all)
	outputs := map[string]string{}
	for _, id := range all {
		step := p.BuildSteps[id]
		if !SafeID(id) || !step.Hermetic || len(step.Commands) == 0 || len(step.Outputs) == 0 ||
			len(step.Tools) == 0 || (len(step.Inputs) == 0 && len(step.DependsOn) == 0) {
			return fmt.Errorf("step %q requires a safe ID, hermetic=true, commands, outputs, tools and source inputs or dependencies", id)
		}
		for _, command := range step.Commands {
			if !commandOK(command) {
				return fmt.Errorf("step %s: invalid command", id)
			}
		}
		for _, tool := range step.Tools {
			if tool == "" || strings.ContainsRune(tool, 0) {
				return fmt.Errorf("step %s: invalid tool", id)
			}
		}
		seen := map[string]bool{}
		for _, file := range append(append([]string{}, step.Inputs...), step.Outputs...) {
			if !MutationRelativePath(file) || seen[file] {
				return fmt.Errorf("step %s: unsafe or duplicate input/output path %q", id, file)
			}
			seen[file] = true
		}
		seen = map[string]bool{}
		for _, name := range step.DependsOn {
			if seen[name] {
				return fmt.Errorf("step %s: duplicate dependency %s", id, name)
			}
			seen[name] = true
		}
		for _, file := range step.Outputs {
			if other, ok := outputs[file]; ok {
				return fmt.Errorf("steps %s and %s declare the same output %s", other, id, file)
			}
			outputs[file] = id
		}
	}
	for _, id := range all {
		for _, file := range p.BuildSteps[id].Outputs {
			for parent := path.Dir(file); parent != "."; parent = path.Dir(parent) {
				if other, ok := outputs[parent]; ok {
					return fmt.Errorf("step %s output %s overlaps step %s output %s", id, file, other, parent)
				}
			}
		}
	}
	if _, err := MutationBuildOrder(p.BuildSteps, all); err != nil {
		return err
	}
	if len(p.BuildTargets) != 0 && len(p.Build) != 0 {
		return fmt.Errorf("build and build_targets cannot be combined")
	}
	if _, err := MutationBuildOrder(p.BuildSteps, p.BuildTargets); err != nil {
		return err
	}
	for id, profile := range p.Profiles {
		if len(profile.BuildTargets) == 0 {
			continue
		}
		if len(profile.Build) != 0 || profile.Cache != nil {
			return fmt.Errorf("profile %s cannot combine build_targets with build or cache", id)
		}
		if _, err := MutationBuildOrder(p.BuildSteps, profile.BuildTargets); err != nil {
			return fmt.Errorf("profile %s: %w", id, err)
		}
	}
	return nil
}

// MutationBuildOrder returns only the target closure, in dependency order.
func MutationBuildOrder(steps map[string]MutationBuildStep, targets []string) ([]string, error) {
	const visiting, done = 1, 2
	state := map[string]int{}
	var ordered []string
	var visit func(string) error
	visit = func(id string) error {
		step, ok := steps[id]
		if !ok {
			return fmt.Errorf("unknown build step %q", id)
		}
		switch state[id] {
		case visiting:
			return fmt.Errorf("build dependency cycle at %s", id)
		case done:
			return nil
		}
		state[id] = visiting
		for _, dep := range step.DependsOn {
			if err := visit(dep); err != nil {
				return fmt.Errorf("step %s: %w", id, err)
			}
		}
		state[id] = done
		ordered = append(ordered, id)
		return nil
	}
	seen := map[string]bool{}
	for _, id := range targets {
		if seen[id] {
			return nil, fmt.Errorf("duplicate build target %q", id)
		}
		seen[id] = true
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	return ordered, nil
}
