package infrastructure

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/plehanov/mutator/internal/domain"
)

func loadState(dir string) (*State, error) {
	var s State
	if err := decodeFile(filepath.Join(dir, "run.json"), &s); err != nil {
		return nil, err
	}
	if s.Version != 1 || !safeID.MatchString(s.RunID) || s.Entries == nil {
		return nil, errors.New("invalid run state")
	}
	for id, e := range s.Entries {
		if e == nil || e.Job.ID != id || validateJob(e.Job) != nil {
			return nil, errors.New("invalid state entry")
		}
	}
	return &s, nil
}

func saveState(s *State) error {
	s.Sequence++
	s.Updated = time.Now().UTC()
	return atomicJSON(filepath.Join(s.Config.StateDir, "run.json"), s)
}

func submit(stateDir, jobPath string) error {
	var j Job
	if err := decodeFile(jobPath, &j); err != nil {
		return err
	}
	if err := validateJob(j); err != nil {
		return err
	}
	return publishJSON(filepath.Join(stateDir, "jobs", j.ID+".json"), j)
}

func submitBatch(stateDir string, jobs []Job, batch string) error {
	if len(jobs) == 0 || !safeID.MatchString(batch) {
		return errors.New("empty or invalid batch")
	}
	return publishJSON(filepath.Join(stateDir, "batches", batch+".json"), BatchManifest{Version: 1, ID: batch, Jobs: jobs})
}

func ingest(s *State) error {
	files, err := filepath.Glob(filepath.Join(s.Config.StateDir, "jobs", "*.json"))
	if err != nil {
		return err
	}
	for _, path := range files {
		var j Job
		if err := decodeFile(path, &j); err != nil {
			return err
		}
		if err := validateJob(j); err != nil {
			return err
		}
		if filepath.Base(path) != j.ID+".json" {
			return errors.New("job filename does not match ID")
		}
		if old := s.Entries[j.ID]; old != nil {
			a, _ := json.Marshal(old.Job)
			b, _ := json.Marshal(j)
			if string(a) != string(b) {
				return errors.New("job ID was replaced: " + j.ID)
			}
			continue
		}
		s.Entries[j.ID] = &Entry{Job: j, Status: "queued", Submitted: time.Now().UTC(), ExitCode: -1, RuntimeKey: domain.RuntimeKey(s.Config, j)}
	}
	return ingestBatches(s)
}

func writeReports(s *State) error {
	if err := atomicJSON(filepath.Join(s.Config.StateDir, "report.json"), s); err != nil {
		return err
	}
	if err := atomicJSON(filepath.Join(s.Config.StateDir, "heuristics.json"), domain.ExportHeuristics(s)); err != nil {
		return err
	}
	return atomicBytes(filepath.Join(s.Config.StateDir, "report.md"), []byte(markdownReport(s)))
}

func markdownReport(s *State) string {
	out := fmt.Sprintf("# Прогон Mutator %s\n\nОбновлено: %s\n\n", s.RunID, s.Updated.Format(time.RFC3339))
	out += "| Задача | Статус | Код | Секунды | Пик MiB | Причина |\n|---|---|---:|---:|---:|---|\n"
	for _, e := range s.Ordered() {
		seconds := float64(0)
		if !e.Started.IsZero() {
			end := e.Finished
			if end.IsZero() {
				end = time.Now()
			}
			seconds = end.Sub(e.Started).Seconds()
		}
		reason, _ := json.Marshal(e.Reason)
		out += fmt.Sprintf("| %s | %s | %d | %.1f | %d | %s |\n", e.Job.ID, e.Status, e.ExitCode, seconds, e.PeakMiB, escapeTable(string(reason)))
	}
	counts := map[string]int64{}
	for _, e := range s.Entries {
		for k, n := range e.Counts {
			counts[k] += n
		}
	}
	b, _ := json.MarshalIndent(counts, "", "  ")
	out += "\n## Результаты адаптера\n\n```json\n" + string(b) + "\n```\n"
	eta, _ := json.Marshal(domain.EstimateBatch(s, ""))
	return out + "\nETA: `" + string(eta) + "`\n"
}
