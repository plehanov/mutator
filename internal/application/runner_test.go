package application

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/ports"
)

func (f *fakeBackend) RemoveCgroup(s string) error { return os.Remove(s) }

type fakeBackend struct {
	ports.Backend
	dir     string
	host    domain.HostSample
	started chan Entry
}

func (f *fakeBackend) Ingest(*State) error                                     { return nil }
func (f *fakeBackend) SaveState(*State) error                                  { return nil }
func (f *fakeBackend) SampleHost(domain.HostSample) (domain.HostSample, error) { return f.host, nil }
func (f *fakeBackend) AncestorHeadroom(string) (int64, error)                  { return 10000, nil }
func (f *fakeBackend) CgroupNumber(string, string) (int64, error)              { return 0, nil }
func (f *fakeBackend) AcquireLock(string) (*os.File, error)                    { return os.CreateTemp(f.dir, "lock") }
func (f *fakeBackend) CreateJobCgroup(_ string, j Job, _ []Core) (string, *os.File, error) {
	path := filepath.Join(f.dir, j.ID)
	if err := os.MkdirAll(path, 0700); err != nil {
		return "", nil, err
	}
	fd, err := os.Open(path)
	return path, fd, err
}
func (f *fakeBackend) Execute(ctx context.Context, _ Config, e Entry, _ string, fd *os.File, _ string, done chan<- Outcome) {
	defer fd.Close()
	f.started <- e
	<-ctx.Done()
	done <- Outcome{ID: e.Job.ID, Status: "cancelled", ExitCode: -1}
}

func testRunner(t *testing.T, mem int64) *Runner {
	t.Helper()
	dir := t.TempDir()
	cfg := Config{StateDir: dir, MemoryMiB: mem, SystemReserveMiB: 64, MaxParallel: 2, MaxCPUBusy: 95, MaxCoreBusy: 40, MaxMemoryPSI: 5, LogLimitMiB: 1}
	f := &fakeBackend{dir: dir, started: make(chan Entry, 4), host: domain.HostSample{
		AvailableMiB: 10000, CoreBusy: map[int]float64{0: 0, 1: 0, 2: 0, 3: 0},
	}}
	return &Runner{c: cfg, backend: f, root: dir, pool: "fake", s: &State{Config: cfg, Entries: map[string]*Entry{}},
		cores:      []Core{{Key: "0,1", CPUs: []int{0, 1}}, {Key: "2,3", CPUs: []int{2, 3}}},
		controller: domain.NewController(2, 2, time.Hour, time.Now()), running: map[string]*Running{}, done: make(chan Outcome, 4)}
}

func addJob(r *Runner, id string, mem int64) {
	r.s.Entries[id] = &Entry{Job: Job{Version: 1, ID: id, Profile: "p", Command: []string{"/usr/bin/true"}, Dir: r.c.StateDir,
		Cores: 1, MemoryMiB: mem, Pids: 32, TimeoutSec: 10, WorkspaceMode: "shared"}, Status: "queued", Submitted: time.Now()}
}

func shutdown(t *testing.T, r *Runner) {
	t.Helper()
	for _, running := range r.running {
		running.cancel()
	}
	for len(r.running) > 0 {
		select {
		case o := <-r.done:
			if err := r.finish(o); err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("executor did not stop")
		}
	}
}

func TestAdmissionUsesWholeNonoverlappingCores(t *testing.T) {
	r := testRunner(t, 256)
	defer shutdown(t, r)
	addJob(r, "a", 64)
	addJob(r, "b", 64)
	for i := 0; i < 2; i++ {
		if err := r.tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	a, b := r.running["a"], r.running["b"]
	if a == nil || b == nil || a.cores[0].Key == b.cores[0].Key {
		t.Fatal("overlapping or missing leases")
	}
	if len(a.cores[0].CPUs) != 2 {
		t.Fatal("partial physical core")
	}
}

func TestAdmissionReservesFutureMemoryGrowth(t *testing.T) {
	r := testRunner(t, 128)
	defer shutdown(t, r)
	addJob(r, "a", 80)
	addJob(r, "b", 64)
	for i := 0; i < 2; i++ {
		if err := r.tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.running) != 1 || r.s.Entries["b"].Reason != "memory reservation" {
		t.Fatal(r.s.Entries["b"])
	}
}

func TestExternalBusySiblingBlocksPhysicalCore(t *testing.T) {
	r := testRunner(t, 256)
	defer shutdown(t, r)
	f := r.backend.(*fakeBackend)
	f.host.CoreBusy[0] = 100
	f.host.CoreBusy[2] = 100
	addJob(r, "a", 64)
	if err := r.tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.running) != 0 {
		t.Fatal("busy sibling was ignored")
	}
}

func TestPauseAndFailedDependencyDoNotLaunch(t *testing.T) {
	r := testRunner(t, 256)
	defer shutdown(t, r)
	addJob(r, "a", 64)
	addJob(r, "b", 64)
	r.s.Entries["a"].Status = "failed"
	r.s.Entries["b"].Job.DependsOn = []string{"a"}
	if err := r.tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.s.Entries["b"].Status != "blocked" {
		t.Fatal(r.s.Entries["b"])
	}
	addJob(r, "c", 64)
	if err := os.MkdirAll(filepath.Join(r.c.StateDir, "control"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.c.StateDir, "control", "pause"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(r.running) != 0 || !r.s.Paused {
		t.Fatal("pause ignored")
	}
}
