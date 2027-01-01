//go:build linux

package infrastructure

import (
	"fmt"
	"io"
	"time"

	"github.com/plehanov/mutator/internal/domain"
)

type MutationBuildStepResult struct {
	ID          string  `json:"id"`
	Profile     string  `json:"profile,omitempty"`
	CacheHit    bool    `json:"cache_hit"`
	DurationSec float64 `json:"duration_sec"`
	ExitCode    int     `json:"exit_code"`
}

func executeMutationBuildGraph(run, source, profileID string, prepared PreparedMutation, targets, env []string, result *MutationResult, out io.Writer) (int, error) {
	order, err := domain.MutationBuildOrder(prepared.Plan.BuildSteps, targets)
	if err != nil {
		return -1, err
	}
	local, persistent := mutationGraphCacheRoots(run, prepared.BuildCacheScope)
	for _, id := range order {
		step := prepared.Plan.BuildSteps[id]
		inputs := buildSourceInputs(prepared.Files, step.Inputs)
		for _, dependency := range step.DependsOn {
			inputs = append(inputs, prepared.Plan.BuildSteps[dependency].Outputs...)
		}
		fmt.Fprintf(out, "BUILD_STEP %s\n", id)
		start := time.Now()
		code, hit, err := executeCachedBuild(local, persistent, source, prepared.ToolHashes, step.Commands, step.MutationBuildCache,
			inputs, env, result.ID == "M0", out)
		result.BuildSteps = append(result.BuildSteps, MutationBuildStepResult{
			ID: id, Profile: profileID, CacheHit: hit, DurationSec: time.Since(start).Seconds(), ExitCode: code,
		})
		if hit {
			result.CacheHits++
		} else {
			result.CacheMisses++
		}
		if err != nil {
			return code, fmt.Errorf("build step %s: %w", id, err)
		}
		if code != 0 {
			result.Reason = fmt.Sprintf("build step %s exited with code %d", id, code)
			return code, nil
		}
	}
	return 0, nil
}
