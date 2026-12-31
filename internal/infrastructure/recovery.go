package infrastructure

import (
	"errors"
	"os"
	"path/filepath"
)

func recoverPool(pool string) error {
	entries, err := os.ReadDir(pool)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if !safeID.MatchString(entry.Name()) {
			return errors.New("unexpected cgroup child: " + entry.Name())
		}
		dir := filepath.Join(pool, entry.Name())
		if err := killCgroup(dir); err != nil {
			return err
		}
		if err := os.Remove(dir); err != nil {
			return err
		}
	}
	if err := killCgroup(pool); err != nil {
		return err
	}
	return os.Remove(pool)
}
