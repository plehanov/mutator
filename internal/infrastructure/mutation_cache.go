//go:build linux

package infrastructure

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/plehanov/mutator/internal/domain"
)

type mutationCacheManifest struct {
	Key   string         `json:"key"`
	Files []MutationFile `json:"files"`
}

func mutationInputMatches(path string, inputs []string) bool {
	for _, input := range inputs {
		if path == input || strings.HasPrefix(path, input+"/") {
			return true
		}
	}
	return false
}

func validateMutationCaches(p domain.MutationPlan, files []MutationFile) error {
	for id, profile := range p.Profiles {
		if profile.Cache != nil {
			if err := validateMutationCacheFiles(*profile.Cache, files); err != nil {
				return fmt.Errorf("profile %s: %w", id, err)
			}
		}
	}
	for id, step := range p.BuildSteps {
		if err := validateMutationCacheFiles(step.MutationBuildCache, files); err != nil {
			return fmt.Errorf("build step %s: %w", id, err)
		}
	}
	return nil
}

func validateMutationCacheFiles(cache domain.MutationBuildCache, files []MutationFile) error {
	for _, input := range cache.Inputs {
		found := false
		for _, f := range files {
			if f.Path == input || strings.HasPrefix(f.Path, input+"/") {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("build input not in snapshot: %s", input)
		}
	}
	for _, output := range cache.Outputs {
		for _, f := range files {
			if output == f.Path || strings.HasPrefix(output, f.Path+"/") || strings.HasPrefix(f.Path, output+"/") {
				return fmt.Errorf("build output overlaps snapshot: %s", output)
			}
		}
		if mutationInputMatches(output, cache.Inputs) {
			return fmt.Errorf("build output overlaps inputs: %s", output)
		}
	}
	return nil
}

func mutationToolHash(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("cache tools must be resolved absolute paths")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("cache tool is not a regular file")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func mutationToolHashes(p domain.MutationPlan) (map[string]string, error) {
	result := map[string]string{}
	record := func(cache domain.MutationBuildCache, commands [][]string) error {
		tools := append([]string{}, cache.Tools...)
		for _, command := range commands {
			tools = append(tools, command[0])
		}
		for _, tool := range tools {
			if _, ok := result[tool]; ok {
				continue
			}
			hash, err := mutationToolHash(tool)
			if err != nil {
				return err
			}
			result[tool] = hash
		}
		return nil
	}
	for id, profile := range p.Profiles {
		if profile.Cache != nil {
			if err := record(*profile.Cache, domain.EffectiveMutationProfile(p, id).Build); err != nil {
				return nil, err
			}
		}
	}
	for _, step := range p.BuildSteps {
		if err := record(step.MutationBuildCache, step.Commands); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func executeMutationBuild(run, source string, prepared PreparedMutation, profile domain.MutationExecutionProfile, env []string, control bool, out io.Writer) (int, bool, error) {
	if profile.Cache == nil {
		for _, command := range profile.Build {
			code, err := runMutationCommand(command, source, env, out)
			if err != nil || code != 0 {
				return code, false, err
			}
		}
		return 0, false, nil
	}
	if err := validateMutationCacheFiles(*profile.Cache, prepared.Files); err != nil {
		return -1, false, err
	}
	return executeCachedBuild(filepath.Join(run, "build-cache"), "", source, prepared.ToolHashes, profile.Build, *profile.Cache,
		buildSourceInputs(prepared.Files, profile.Cache.Inputs), env, control, out)
}

func buildSourceInputs(files []MutationFile, selectors []string) []string {
	var paths []string
	for _, f := range files {
		if mutationInputMatches(f.Path, selectors) {
			paths = append(paths, f.Path)
		}
	}
	return paths
}

func executeCachedBuild(cacheRoot, persistent, source string, toolHashes map[string]string, commands [][]string, cache domain.MutationBuildCache, paths, env []string, control bool, out io.Writer) (int, bool, error) {
	// Both M0 and mutants see the same effective build environment. Task IDs
	// assigned CPU numbers and transient runner metadata are not build inputs.
	var buildEnv []string
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "MUTATOR_JOB_ID", "MUTATOR_CPUS", "PWD", "OLDPWD",
			"INVOCATION_ID", "SYSTEMD_EXEC_PID", "JOURNAL_STREAM",
			"MEMORY_PRESSURE_WATCH", "MEMORY_PRESSURE_WRITE", "NOTIFY_SOCKET":
			continue
		}
		buildEnv = append(buildEnv, entry)
	}
	tools := map[string]string{}
	toolPaths := append([]string{}, cache.Tools...)
	for _, command := range commands {
		toolPaths = append(toolPaths, command[0])
	}
	for _, tool := range toolPaths {
		hash, err := mutationToolHash(tool)
		if err != nil {
			return -1, false, err
		}
		if hash != toolHashes[tool] {
			return -1, false, fmt.Errorf("cache tool changed since preparation: %s", tool)
		}
		tools[tool] = hash
	}
	var inputs []MutationFile
	for _, name := range paths {
		b, mode, err := mutationRead(source, name)
		if err != nil {
			return -1, false, err
		}
		inputs = append(inputs, MutationFile{Path: name, Hash: mutationHash(b), Mode: mode})
	}
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].Path < inputs[j].Path })
	platform := ""
	if persistent != "" {
		platform = runtime.GOOS + "/" + runtime.GOARCH
	}
	keyData, err := json.Marshal(struct {
		Version  int
		Build    [][]string
		Cache    *domain.MutationBuildCache
		Inputs   []MutationFile
		Tools    map[string]string
		Env      []string
		Platform string `json:",omitempty"`
	}{1, commands, &cache, inputs, tools, buildEnv, platform})
	if err != nil {
		return -1, false, err
	}
	key := mutationHash(keyData)
	if err := os.MkdirAll(cacheRoot, 0700); err != nil {
		return -1, false, err
	}
	entry := filepath.Join(cacheRoot, key)
	var manifest mutationCacheManifest
	manifestErr := decodeFile(filepath.Join(entry, "manifest.json"), &manifest)
	if os.IsNotExist(manifestErr) && persistent != "" {
		saved := filepath.Join(persistent, key)
		manifestErr = readPersistentMutationManifest(saved, &manifest)
		if manifestErr == nil {
			entry = saved
			fmt.Fprintf(out, "BUILD_CACHE_PERSISTENT key=%s\n", key)
		}
	}
	hit := manifestErr == nil
	if manifestErr != nil && !os.IsNotExist(manifestErr) {
		return -1, false, manifestErr
	}
	if !hit {
		tmp, err := os.MkdirTemp(filepath.Dir(source), ".build-")
		if err != nil {
			return -1, false, err
		}
		defer os.RemoveAll(tmp)
		work := filepath.Join(tmp, "work")
		if err := os.Mkdir(work, 0700); err != nil {
			return -1, false, err
		}
		// Сборка не видит остальные исходники через относительные пути.
		for _, input := range inputs {
			b, mode, err := mutationRead(source, input.Path)
			if err != nil {
				return -1, false, err
			}
			if mutationHash(b) != input.Hash {
				return -1, false, errors.New("build input changed")
			}
			if err := mutationWrite(filepath.Join(work, input.Path), b, mode); err != nil {
				return -1, false, err
			}
		}
		for _, command := range commands {
			code, err := runMutationCommand(command, work, buildEnv, out)
			if err != nil || code != 0 {
				return code, false, err
			}
		}
		manifest.Key = key
		for _, output := range cache.Outputs {
			b, mode, err := mutationRead(work, output)
			if err != nil {
				return -1, false, fmt.Errorf("cache output %s: %w", output, err)
			}
			manifest.Files = append(manifest.Files, MutationFile{Path: output, Hash: mutationHash(b), Mode: mode})
			if err := mutationWrite(filepath.Join(tmp, "artifacts", output), b, mode&^0222); err != nil {
				return -1, false, err
			}
		}
		if control {
			// Только контроль готовит общий кэш. Планировщик пропускает
			// мутантов к нему после успешного исхода всей cgroup контроля.
			if err := atomicJSON(filepath.Join(tmp, "manifest.json"), manifest); err != nil {
				return -1, false, err
			}
			if err := os.RemoveAll(work); err != nil {
				return -1, false, err
			}
			if err := os.Rename(tmp, entry); err != nil {
				return -1, false, err
			}
		} else {
			// Артефакты мутанта остаются частными: результат задания ещё неизвестен.
			entry = tmp
		}
	}
	if manifest.Key != key || len(manifest.Files) != len(cache.Outputs) {
		return -1, hit, errors.New("invalid build cache manifest")
	}
	for i, f := range manifest.Files {
		if f.Path != cache.Outputs[i] {
			return -1, hit, errors.New("invalid build cache output path")
		}
		b, err := readMutationCacheArtifact(entry, f)
		if err != nil {
			return -1, hit, err
		}
		// Несколько профилей M0 могут иметь одинаковое имя артефакта:
		// предыдущая личная копия удаляется, общий кэш никогда не меняется.
		target := filepath.Join(source, f.Path)
		if _, _, err := mutationRead(source, f.Path); err == nil {
			if err := os.Remove(target); err != nil {
				return -1, hit, err
			}
		} else if !os.IsNotExist(err) {
			return -1, hit, err
		}
		if err := mutationWrite(target, b, f.Mode|0200); err != nil {
			return -1, hit, err
		}
	}
	fmt.Fprintf(out, "BUILD_CACHE key=%s hit=%t\n", key, hit)
	return 0, hit, nil
}
