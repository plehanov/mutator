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
		if profile.Cache == nil {
			continue
		}
		for _, input := range profile.Cache.Inputs {
			found := false
			for _, f := range files {
				found = found || mutationInputMatches(f.Path, []string{input})
			}
			if !found {
				return fmt.Errorf("profile %s: cache input not in snapshot: %s", id, input)
			}
		}
		for _, output := range profile.Cache.Outputs {
			for _, f := range files {
				if output == f.Path || strings.HasPrefix(output, f.Path+"/") || strings.HasPrefix(f.Path, output+"/") {
					return fmt.Errorf("profile %s: cache output overlaps snapshot: %s", id, output)
				}
			}
			if mutationInputMatches(output, profile.Cache.Inputs) {
				return fmt.Errorf("profile %s: cache output overlaps inputs", id)
			}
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
	for id, profile := range p.Profiles {
		if profile.Cache == nil {
			continue
		}
		effective := domain.EffectiveMutationProfile(p, id)
		tools := append([]string{}, profile.Cache.Tools...)
		for _, command := range effective.Build {
			tools = append(tools, command[0])
		}
		for _, tool := range tools {
			if _, ok := result[tool]; ok {
				continue
			}
			hash, err := mutationToolHash(tool)
			if err != nil {
				return nil, err
			}
			result[tool] = hash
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
	cache := profile.Cache
	// Both M0 and mutants see the same effective build environment. Task IDs
	// and assigned CPU numbers are execution metadata, not build inputs.
	var buildEnv []string
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		switch name {
		case "MUTATOR_JOB_ID", "MUTATOR_CPUS", "PWD", "OLDPWD":
			continue
		}
		buildEnv = append(buildEnv, entry)
	}
	if err := validateMutationCaches(prepared.Plan, prepared.Files); err != nil {
		return -1, false, err
	}
	tools := map[string]string{}
	toolPaths := append([]string{}, cache.Tools...)
	for _, command := range profile.Build {
		toolPaths = append(toolPaths, command[0])
	}
	for _, tool := range toolPaths {
		hash, err := mutationToolHash(tool)
		if err != nil {
			return -1, false, err
		}
		if hash != prepared.ToolHashes[tool] {
			return -1, false, fmt.Errorf("cache tool changed since preparation: %s", tool)
		}
		tools[tool] = hash
	}
	var inputs []MutationFile
	for _, f := range prepared.Files {
		if !mutationInputMatches(f.Path, cache.Inputs) {
			continue
		}
		b, mode, err := mutationRead(source, f.Path)
		if err != nil {
			return -1, false, err
		}
		inputs = append(inputs, MutationFile{Path: f.Path, Hash: mutationHash(b), Mode: mode})
	}
	sort.Slice(inputs, func(i, j int) bool { return inputs[i].Path < inputs[j].Path })
	keyData, err := json.Marshal(struct {
		Version int
		Build   [][]string
		Cache   *domain.MutationBuildCache
		Inputs  []MutationFile
		Tools   map[string]string
		Env     []string
	}{1, profile.Build, cache, inputs, tools, buildEnv})
	if err != nil {
		return -1, false, err
	}
	key := mutationHash(keyData)
	cacheRoot := filepath.Join(run, "build-cache")
	if err := os.MkdirAll(cacheRoot, 0700); err != nil {
		return -1, false, err
	}
	entry := filepath.Join(cacheRoot, key)
	var manifest mutationCacheManifest
	manifestErr := decodeFile(filepath.Join(entry, "manifest.json"), &manifest)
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
		for _, command := range profile.Build {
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
		b, _, err := mutationRead(filepath.Join(entry, "artifacts"), f.Path)
		if err != nil {
			return -1, hit, err
		}
		if mutationHash(b) != f.Hash {
			return -1, hit, errors.New("build cache artifact hash mismatch")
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
