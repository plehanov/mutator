//go:build linux

package infrastructure

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeInventoryBatch(t testing.TB, count int) *State {
	t.Helper()
	s := &State{Config: Config{StateDir: t.TempDir()}, Entries: map[string]*Entry{}}
	jobs := make([]Job, count)
	for i := range jobs {
		jobs[i] = Job{Version: 1, ID: fmt.Sprintf("job-%05d", i), Batch: "batch", Profile: "fixture",
			Command: []string{"/bin/true"}, Dir: s.Config.StateDir, Cores: 1, MemoryMiB: 32, Pids: 16, TimeoutSec: 10}
	}
	if err := submitBatch(s.Config.StateDir, jobs, "batch"); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestQueueInventorySeesChangesAndRevalidatesOnRecovery(t *testing.T) {
	s := writeInventoryBatch(t, 2)
	backend := NewRunnerBackend()
	if err := backend.Ingest(s); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Config.StateDir, "batches", "batch.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(data), "/bin/true", "/bin/echo", 1)
	if err := os.WriteFile(path, []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := backend.Ingest(s); err == nil || !strings.Contains(err.Error(), "job ID collision") {
		t.Fatalf("replacement with preserved size and mtime was ignored: %v", err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	recovered := &State{Config: s.Config, Entries: map[string]*Entry{}}
	if err := backend.Ingest(recovered); err != nil || len(recovered.Entries) != 2 {
		t.Fatalf("new state did not revalidate spool: %v", err)
	}
}

func BenchmarkQueueInventoryLargeBatch(b *testing.B) {
	for _, cached := range []bool{false, true} {
		b.Run(fmt.Sprintf("cached=%t", cached), func(b *testing.B) {
			s := writeInventoryBatch(b, 10000)
			backend := Backend{}
			if cached {
				backend = NewRunnerBackend()
			}
			if err := backend.Ingest(s); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if err := backend.Ingest(s); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
