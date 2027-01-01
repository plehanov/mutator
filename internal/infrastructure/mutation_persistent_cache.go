//go:build linux

package infrastructure

import (
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

func mutationGraphCacheRoots(run, scope string) (local, persistent string) {
	if scope == "" {
		return filepath.Join(run, "build-cache"), ""
	}
	return filepath.Join(run, "build-graph-cache"),
		filepath.Join(filepath.Dir(filepath.Dir(run)), "mutation-build-cache", "v1", scope)
}

func readPersistentMutationManifest(entry string, manifest *mutationCacheManifest) error {
	info, err := os.Lstat(entry)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("invalid persistent build cache entry: %s", entry)
	}
	if err := decodeFile(filepath.Join(entry, "manifest.json"), manifest); err != nil {
		return fmt.Errorf("invalid persistent build cache manifest at %s: %v", entry, err)
	}
	return nil
}

func readMutationCacheArtifact(entry string, file MutationFile) ([]byte, error) {
	if file.Mode != file.Mode.Perm() {
		return nil, errors.New("invalid build cache artifact mode")
	}
	data, _, err := mutationRead(filepath.Join(entry, "artifacts"), file.Path)
	if err != nil {
		return nil, err
	}
	if mutationHash(data) != file.Hash {
		return nil, fmt.Errorf("build cache artifact hash mismatch: %s", file.Path)
	}
	return data, nil
}

// PublishMutationBuildCache is called only after the scheduler and the
// mutation report agree that M0 succeeded. Workers write only run-local entries.
func PublishMutationBuildCache(run string, prepared PreparedMutation) error {
	if prepared.BuildCacheScope == "" {
		return nil
	}
	local, persistent := mutationGraphCacheRoots(run, prepared.BuildCacheScope)
	entries, err := os.ReadDir(local)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		key := entry.Name()
		if !entry.IsDir() || len(key) != 64 || strings.ToLower(key) != key {
			return fmt.Errorf("invalid build cache entry: %s", key)
		}
		if _, err := hex.DecodeString(key); err != nil {
			return fmt.Errorf("invalid build cache key: %s", key)
		}
		if err := publishMutationCacheEntry(filepath.Join(local, key), persistent, key); err != nil {
			return fmt.Errorf("build cache entry %s: %w", key, err)
		}
	}
	return nil
}

func publishMutationCacheEntry(local, persistent, key string) error {
	var manifest mutationCacheManifest
	if err := decodeFile(filepath.Join(local, "manifest.json"), &manifest); err != nil {
		return err
	}
	if manifest.Key != key || len(manifest.Files) == 0 {
		return errors.New("invalid run-local build cache manifest")
	}
	if err := os.MkdirAll(persistent, 0700); err != nil {
		return err
	}
	dest := filepath.Join(persistent, key)
	checkExisting := func() error {
		var saved mutationCacheManifest
		if err := readPersistentMutationManifest(dest, &saved); err != nil {
			return err
		}
		if saved.Key != key || !slices.Equal(saved.Files, manifest.Files) {
			return errors.New("different outputs for the same build key")
		}
		for _, file := range saved.Files {
			if _, err := readMutationCacheArtifact(dest, file); err != nil {
				return err
			}
		}
		return nil
	}
	if _, err := os.Lstat(dest); err == nil {
		return checkExisting()
	} else if !os.IsNotExist(err) {
		return err
	}
	tmp, err := os.MkdirTemp(persistent, ".publish-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, file := range manifest.Files {
		data, err := readMutationCacheArtifact(local, file)
		if err != nil {
			return err
		}
		if err := atomicBytes(filepath.Join(tmp, "artifacts", file.Path), data); err != nil {
			return err
		}
	}
	if err := atomicJSON(filepath.Join(tmp, "manifest.json"), manifest); err != nil {
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
			return checkExisting()
		}
		return err
	}
	dir, err := os.Open(persistent)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
