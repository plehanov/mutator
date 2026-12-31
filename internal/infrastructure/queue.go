package infrastructure

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	"github.com/plehanov/mutator/internal/domain"
)

func publishJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".publish-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(append(b, '\n')); err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	if err := os.Link(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func ingestBatches(s *State) error {
	files, err := filepath.Glob(filepath.Join(s.Config.StateDir, "batches", "*.json"))
	if err != nil {
		return err
	}
	for _, path := range files {
		var b BatchManifest
		if err := decodeFile(path, &b); err != nil {
			return err
		}
		if b.Version != 1 || !safeID.MatchString(b.ID) || len(b.Jobs) == 0 ||
			filepath.Base(path) != b.ID+".json" {
			return errors.New("invalid batch manifest: " + path)
		}
		seen := map[string]bool{}
		for _, j := range b.Jobs {
			if err := validateJob(j); err != nil {
				return err
			}
			if j.Batch != b.ID || seen[j.ID] {
				return errors.New("invalid or duplicate batch job")
			}
			seen[j.ID] = true
			if old := s.Entries[j.ID]; old != nil && !reflect.DeepEqual(old.Job, j) {
				return fmt.Errorf("job ID collision: %s", j.ID)
			}
		}
		for _, j := range b.Jobs {
			if s.Entries[j.ID] == nil {
				s.Entries[j.ID] = &Entry{Job: j, Status: "queued", Submitted: time.Now().UTC(), ExitCode: -1, RuntimeKey: domain.RuntimeKey(s.Config, j)}
			}
		}
	}
	return nil
}
