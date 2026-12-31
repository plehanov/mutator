package infrastructure

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func jobFixture(dir string) Job {
	return Job{Version: 1, ID: "test", Profile: "test-v1", Command: []string{"/usr/bin/true"}, Dir: dir, Cores: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 10}
}

func TestParseCPUList(t *testing.T) {
	for _, s := range []string{"", "3-1", "-1", "1-2-3", "x", "0-99999999"} {
		if _, err := parseCPUList(s); err == nil {
			t.Fatal(s)
		}
	}
	cpus, err := parseCPUList("0-2,2,7")
	if err != nil || cpuString(cpus) != "0,1,2,7" {
		t.Fatal(cpus, err)
	}
}

func TestAtomicPublicationAndDuplicateID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "x.json")
	if err := publishJSON(path, map[string]int{"x": 1}); err != nil {
		t.Fatal(err)
	}
	if err := publishJSON(path, map[string]int{"x": 2}); err == nil {
		t.Fatal("replaced existing ID")
	}
	var got map[string]int
	if err := decodeFile(path, &got); err != nil || got["x"] != 1 {
		t.Fatal(got, err)
	}
	if err := atomicJSON(path, map[string]int{"x": 3}); err != nil {
		t.Fatal(err)
	}
	if err := decodeFile(path, &got); err != nil || got["x"] != 3 {
		t.Fatal(got, err)
	}
}

func TestStrictJSON(t *testing.T) {
	p := filepath.Join(t.TempDir(), "j.json")
	for _, body := range []string{`{"unknown":1}`, `{} {}`, `{} rubbish`} {
		if err := os.WriteFile(p, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		var j Job
		if decodeFile(p, &j) == nil {
			t.Fatal(body)
		}
	}
}

func TestLogQuotaContinuesDraining(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "log")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	log := &cappedLog{f: f, remaining: 4}
	for i := 0; i < 2; i++ {
		if n, err := log.Write([]byte("abcdef")); n != 6 || err != nil {
			t.Fatal(n, err)
		}
	}
	if !log.truncated {
		t.Fatal("truncation not recorded")
	}
	data, err := os.ReadFile(f.Name())
	if err != nil || !bytes.Equal(data, []byte("abcd")) {
		t.Fatal(string(data), err)
	}
}

func TestToolsAndThreadBudget(t *testing.T) {
	j := jobFixture(t.TempDir())
	j.Command = []string{"@true", "{{threads}}", "{{cores}}"}
	j.Threads = 3
	c := Config{Tools: Toolchain{Executables: map[string]string{"true": "/usr/bin/true"}, PathDirs: []string{"/usr/bin"}, Env: map[string]string{"JAVA_HOME": "/opt/java"}}}
	cmd, env, err := resolveTools(c, j, "/tmp/result", []Core{{Key: "0,1", CPUs: []int{0, 1}}})
	if err != nil || strings.Join(cmd, " ") != "/usr/bin/true 3 1" {
		t.Fatal(cmd, err)
	}
	all := strings.Join(env, "\n")
	for _, want := range []string{"OMP_NUM_THREADS=3", "MUTATOR_PHYSICAL_CORES=1", "MUTATOR_THREADS=3", "JAVA_HOME=/opt/java"} {
		if !strings.Contains(all, want) {
			t.Fatal(want)
		}
	}
	j.Command[0] = "@missing"
	if _, _, err := resolveTools(c, j, "", nil); err == nil {
		t.Fatal("missing tool accepted")
	}
}

func TestPersistentBatchAndCollision(t *testing.T) {
	dir := t.TempDir()
	j := jobFixture(dir)
	j.ID = "batch.test"
	j.Batch = "batch"
	if err := submitBatch(dir, []Job{j}, "batch"); err != nil {
		t.Fatal(err)
	}
	s := &State{Version: 1, RunID: "run", Config: Config{StateDir: dir}, Entries: map[string]*Entry{}}
	if err := ingest(s); err != nil {
		t.Fatal(err)
	}
	if len(s.Entries) != 1 || s.Entries[j.ID].RuntimeKey == "" {
		t.Fatal(s)
	}
	if err := ingest(s); err != nil {
		t.Fatal(err)
	}
	if err := saveState(s); err != nil {
		t.Fatal(err)
	}
	got, err := loadState(dir)
	if err != nil || got.Sequence != 1 {
		t.Fatal(got, err)
	}
	if domain.RuntimeKey(s.Config, j) != got.Entries[j.ID].RuntimeKey {
		t.Fatal("lost runtime identity")
	}
}

func TestFlockExclusion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	a, err := acquireLock(path)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if b, err := acquireLock(path); err == nil {
		b.Close()
		t.Fatal("double lock")
	}
}
