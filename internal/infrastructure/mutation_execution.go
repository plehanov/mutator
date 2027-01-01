//go:build linux

package infrastructure

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/plehanov/mutator/internal/domain"
)

func mutationEnvironment(p domain.MutationExecutionProfile, named bool) []string {
	env := map[string]string{}
	for _, entry := range os.Environ() {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			env[k] = v
		}
	}
	for k, v := range p.Env {
		env[k] = v
	}
	// Эти значения не являются входами клиентских команд. Удаляем их и из
	// реальной среды, и из ключа кэша, а не только маскируем в хеше.
	delete(env, "MUTATOR_RESULT_FILE")
	if named {
		threads := p.Resources.Threads
		if threads == 0 {
			threads = p.Resources.Cores
		}
		n := strconv.Itoa(threads)
		for _, k := range []string{"OMP_NUM_THREADS", "OPENBLAS_NUM_THREADS", "MKL_NUM_THREADS", "GOMAXPROCS"} {
			if _, explicit := p.Env[k]; !explicit {
				env[k] = n
			}
		}
		env["MUTATOR_THREADS"] = n
		env["MUTATOR_PHYSICAL_CORES"] = strconv.Itoa(p.Resources.Cores)
		env["MUTATOR_MEMORY_MIB"] = strconv.FormatInt(p.Resources.MemoryMiB, 10)
	}
	var result []string
	for k, v := range env {
		result = append(result, k+"="+v)
	}
	sort.Strings(result)
	return result
}

func runMutationCommand(command []string, dir string, env []string, out io.Writer) (int, error) {
	command = append([]string(nil), command...)
	var threads, cores string
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		switch key {
		case "MUTATOR_THREADS":
			threads = value
		case "MUTATOR_PHYSICAL_CORES":
			cores = value
		}
	}
	for i := 1; i < len(command); i++ {
		command[i] = strings.ReplaceAll(command[i], "{{threads}}", threads)
		command[i] = strings.ReplaceAll(command[i], "{{cores}}", cores)
	}
	fmt.Fprintf(out, "COMMAND %q\n", command)
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, out, out
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), nil
		}
		return -1, err
	}
	return 0, nil
}

func executeMutationProfiles(run, source string, prepared PreparedMutation, mutant domain.Mutation, result MutationResult, out io.Writer) (MutationResult, error) {
	profiles := []string{mutant.Profile}
	if result.ID == "M0" {
		profiles = domain.SelectedMutationProfiles(prepared.Plan, prepared.Selected)
	}
	for i, profileID := range profiles {
		profile := domain.EffectiveMutationProfile(prepared.Plan, profileID)
		profileSource := source
		if result.ID == "M0" && len(profiles) > 1 {
			start := time.Now()
			profileSource = filepath.Join(run, "tasks", "M0", "controls", strconv.Itoa(i))
			if err := os.MkdirAll(filepath.Dir(profileSource), 0700); err != nil {
				return result, err
			}
			if err := os.Mkdir(profileSource, 0700); err != nil {
				return result, err
			}
			for _, file := range prepared.Files {
				b, mode, err := mutationRead(filepath.Join(run, "snapshot"), file.Path)
				if err != nil {
					return result, err
				}
				if mutationHash(b) != file.Hash {
					return result, errors.New("control snapshot hash mismatch")
				}
				if err := mutationWrite(filepath.Join(profileSource, file.Path), b, mode); err != nil {
					return result, err
				}
			}
			result.CopySec += time.Since(start).Seconds()
		}
		result.ProfilesRun = append(result.ProfilesRun, profileID)
		env := mutationEnvironment(profile, profileID != "" || len(profiles) > 1)
		start := time.Now()
		var code int
		var err error
		if len(profile.BuildTargets) != 0 {
			code, err = executeMutationBuildGraph(run, profileSource, profileID, prepared, profile.BuildTargets, env, &result, out)
		} else {
			var hit bool
			code, hit, err = executeMutationBuild(run, profileSource, prepared, profile, env, result.ID == "M0", out)
			if profile.Cache != nil {
				if hit {
					result.CacheHits++
				} else {
					result.CacheMisses++
				}
			}
		}
		result.BuildSec += time.Since(start).Seconds()
		if err != nil {
			result.Reason = err.Error()
			result.FailureKind = "launch_or_cache_error"
			return result, nil
		}
		if code != 0 {
			result.Status, result.ExitCode = "build_error", code
			result.FailureKind = "build_exit"
			if code < 0 {
				result.Status, result.FailureKind = "build_crash", "signal"
			}
			return result, nil
		}
		tests := profile.Tests
		if result.ID != "M0" {
			tests = domain.MutationTestsFor(tests, mutant)
		}
		for _, test := range tests {
			start = time.Now()
			code, err := runMutationCommand(test.Command, profileSource, env, out)
			result.TestSec += time.Since(start).Seconds()
			result.TestsRun = append(result.TestsRun, test.ID)
			result.ExitCode, result.Test = code, test.ID
			if err != nil {
				result.Reason, result.FailureKind = err.Error(), "launch_error"
				return result, nil
			}
			if code == 0 {
				continue
			}
			result.Status, result.FailureKind = "test_error", "unexpected_exit"
			if code < 0 {
				result.Status, result.FailureKind = "test_crash", "signal"
			}
			for _, crash := range test.CrashExitCodes {
				if code == crash {
					result.Status, result.FailureKind = "test_crash", "declared_crash"
				}
			}
			for _, kill := range test.KillExitCodes {
				if code == kill {
					result.Status, result.FailureKind = "killed", "assertion"
				}
			}
			if result.ID == "M0" {
				result.Status = "control_failed"
			}
			return result, nil
		}
	}
	result.Test, result.ExitCode = "", 0
	switch {
	case result.ID == "M0":
		result.Status = "baseline_clean"
	case mutant.Equivalent:
		result.Status = "equivalent"
	default:
		result.Status = "survived"
	}
	return result, nil
}
