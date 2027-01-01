//go:build linux

package application

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/ports"
)

type Config = domain.Config
type State = domain.State
type Job = domain.Job
type Core = domain.Core
type Entry = domain.Entry
type Outcome = domain.Outcome

const MiB = domain.MiB

type Running struct {
	cancel context.CancelFunc
	cores  []Core
	locks  []*os.File
	cgroup string
}

type Runner struct {
	backend    ports.Backend
	controller *domain.Controller
	c          Config
	s          *State
	pool       string
	cores      []Core
	running    map[string]*Running
	done       chan Outcome
	root       string
}

func Run(ctx context.Context, c Config, backend ports.Backend, seed *domain.Heuristics, emit func(*State) error) (err error) {
	if err := domain.ValidateHeuristics(seed, time.Now()); err != nil {
		return err
	}
	root, err := backend.LockRoot()
	if err != nil {
		return err
	}
	// Постоянная отметка запрещает конкурирующий пул после сбоя с живыми потомками.
	global, err := backend.AcquireLock(filepath.Join(root, "runner.lock"))
	if err != nil {
		return fmt.Errorf("another pool is running for this user: %w", err)
	}
	defer global.Close()
	marker := filepath.Join(root, "active.json")
	var active struct {
		StateDir string `json:"state_dir"`
	}
	if err := backend.DecodeFile(marker, &active); err == nil {
		if active.StateDir != c.StateDir {
			return fmt.Errorf("unfinished workspace %s must be recovered first; refusing competing pool", active.StateDir)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(c.StateDir, 0700); err != nil {
		return err
	}
	local, err := backend.AcquireLock(filepath.Join(c.StateDir, "runner.lock"))
	if err != nil {
		return err
	}
	defer local.Close()
	s, err := backend.LoadState(c.StateDir)
	if os.IsNotExist(err) {
		s = &State{Version: 1, RunID: fmt.Sprintf("%d-%d", time.Now().UnixNano(), os.Getpid()), Config: c, Entries: map[string]*Entry{}}
	} else if err != nil {
		return err
	} else if s.Config.StateDir != c.StateDir {
		return errors.New("state_dir does not match stored state")
	}
	if seed != nil {
		s.Seed = seed
	}
	r := &Runner{backend: backend, c: c, s: s, root: root, running: map[string]*Running{}, done: make(chan Outcome, c.MaxParallel)}
	r.pool = filepath.Join(s.Config.CgroupParent, "mutator-"+s.RunID)
	if err := backend.AtomicJSON(marker, activeMarker(c.StateDir)); err != nil {
		return err
	}
	if err := backend.SaveState(s); err != nil {
		return err
	}
	if err := backend.RecoverPool(r.pool); err != nil {
		return err
	}
	s.Config = c
	for _, e := range s.Entries {
		if e.Status == "running" {
			e.Status, e.Reason, e.Finished = "interrupted", "runner crashed; descendants cleaned; no automatic retry", time.Now().UTC()
		}
	}
	if err := backend.SaveState(s); err != nil {
		return err
	}
	pool, err := backend.CreatePool(c, s.RunID)
	if err != nil {
		// Процессы ещё не запущены; отметка восстановления не нужна.
		_ = os.Remove(marker)
		return err
	}
	r.pool = pool
	defer func() {
		for _, running := range r.running {
			running.cancel()
		}
		for len(r.running) > 0 {
			outcome := <-r.done
			if cleanupErr := r.finish(outcome); cleanupErr != nil {
				err = errors.Join(err, cleanupErr)
			}
		}
		if cleanErr := backend.RecoverPool(pool); cleanErr != nil {
			err = errors.Join(err, cleanErr)
		} else {
			_ = os.Remove(marker)
		}
		s.Phase = "completed"
		if err != nil {
			s.Phase = "stopped"
		}
		if saveErr := backend.SaveState(s); saveErr != nil {
			err = errors.Join(err, saveErr)
		}
		if reportErr := backend.WriteReports(s); reportErr != nil {
			err = errors.Join(err, reportErr)
		}
	}()
	r.cores, err = backend.DiscoverCores()
	if err != nil {
		return err
	}
	if len(r.cores) <= c.ReserveCores {
		return errors.New("no physical cores remain after reserve_cores")
	}
	r.cores = r.cores[c.ReserveCores:]
	// Каждое выдаваемое ядро должно целиком входить в делегированный cpuset.
	effective, err := backend.ReadText(filepath.Join(pool, "cpuset.cpus.effective"))
	if err != nil && c.AffinityMode != "process" {
		return err
	}
	var allowed []int
	if c.AffinityMode == "process" {
		for _, core := range r.cores {
			allowed = append(allowed, core.CPUs...)
		}
	} else {
		allowed, err = backend.ParseCPUList(effective)
		if err != nil {
			return err
		}
	}
	cpuSet := map[int]bool{}
	for _, cpu := range allowed {
		cpuSet[cpu] = true
	}
	filtered := r.cores[:0]
	for _, core := range r.cores {
		ok := true
		for _, cpu := range core.CPUs {
			ok = ok && cpuSet[cpu]
		}
		if ok {
			filtered = append(filtered, core)
		}
	}
	r.cores = filtered
	if len(r.cores) == 0 {
		return errors.New("delegated cpuset has no complete physical cores")
	}
	s.PhysicalCores = len(r.cores)
	cpuInfo, err := backend.ReadText("/proc/cpuinfo")
	if err != nil {
		return err
	}
	model := ""
	for _, line := range strings.Split(cpuInfo, "\n") {
		if strings.HasPrefix(line, "model name") || strings.HasPrefix(line, "CPU part") {
			model = line
			break
		}
	}
	fingerprint := sha256.Sum256([]byte(fmt.Sprintf("%s|%v", model, r.cores)))
	s.HardwareKey = fmt.Sprintf("%x", fingerprint)
	initial := domain.SeedParallel(s.Seed, s.HardwareKey, c.InitialParallel, c.MaxParallel, time.Now())
	r.controller = domain.NewController(initial, c.MaxParallel, time.Duration(c.TuneWindowSec)*time.Second, time.Now())
	s.Phase = "running"
	ticker := time.NewTicker(time.Duration(c.PollMS) * time.Millisecond)
	defer ticker.Stop()
	var lastReport time.Time
	reportDirty := false
	for {
		if err := r.tick(ctx); err != nil {
			return err
		}
		if err := backend.SaveState(s); err != nil {
			return err
		}
		if reportDirty && time.Since(lastReport) >= time.Second {
			if err := backend.WriteReports(s); err != nil {
				return err
			}
			lastReport, reportDirty = time.Now(), false
		}
		if emit != nil {
			if err := emit(s); err != nil {
				return err
			}
		}
		if c.ExitWhenIdle && !s.Paused && len(r.running) == 0 && !hasQueued(s) {
			for _, e := range s.Entries {
				if e.Status != "succeeded" {
					return errors.New("run completed with unsuccessful tasks; see report")
				}
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case o := <-r.done:
			if err := r.finish(o); err != nil {
				return err
			}
			if err := backend.SaveState(s); err != nil {
				return err
			}
			// Status is durable immediately. Derived reports are refreshed
			// at most once per second and flushed on shutdown.
			reportDirty = true
		case <-ticker.C:
		}
	}
}

func activeMarker(dir string) any {
	return struct {
		StateDir string `json:"state_dir"`
	}{dir}
}

func hasQueued(s *State) bool {
	for _, e := range s.Entries {
		if e.Status == "queued" {
			return true
		}
	}
	return false
}

func (r *Runner) finish(o Outcome) error {
	running := r.running[o.ID]
	if running == nil {
		return errors.New("unexpected completion: " + o.ID)
	}
	// При ошибке очистки планирование прекращается; весь пул восстанавливается.
	if o.CleanupError != nil {
		delete(r.running, o.ID)
		for _, f := range running.locks {
			defer f.Close()
		}
		return o.CleanupError
	}
	if err := r.backend.RemoveCgroup(running.cgroup); err != nil {
		delete(r.running, o.ID)
		for _, f := range running.locks {
			f.Close()
		}
		return err
	}
	for _, f := range running.locks {
		f.Close()
	}
	running.cancel()
	delete(r.running, o.ID)
	e := r.s.Entries[o.ID]
	e.Status, e.Reason, e.ExitCode = o.Status, o.Reason, o.ExitCode
	e.PeakMiB, e.LogTruncated, e.Counts = o.PeakMiB, o.Truncated, o.Counts
	e.CPUUsec = o.CPUUsec
	e.Finished = time.Now().UTC()
	if r.controller != nil {
		r.controller.Complete(domain.EntryKey(r.c, e), e.Status == "succeeded")
	}
	return nil
}

func (r *Runner) tick(ctx context.Context) error {
	s := r.s
	if err := r.backend.Ingest(s); err != nil {
		return err
	}
	s.Paused = fileExists(filepath.Join(r.c.StateDir, "control", "pause"))
	for id, e := range s.Entries {
		if fileExists(filepath.Join(r.c.StateDir, "control", "cancel", id)) {
			if running := r.running[id]; running != nil {
				running.cancel()
			} else if e.Status == "queued" {
				e.Status, e.Reason, e.Finished = "cancelled", "cancel requested", time.Now().UTC()
			}
		}
	}
	host, err := r.backend.SampleHost(s.Host)
	if err != nil {
		return err
	}
	s.Host = host
	ancestorFree, err := r.backend.AncestorHeadroom(r.pool)
	if err != nil {
		return err
	}
	r.controller.Update(time.Now(), host.MemoryPSI >= r.c.MaxMemoryPSI)
	s.ParallelTarget, s.TuningReason = r.controller.Target, r.controller.Reason
	s.Waiting = ""
	if s.Paused {
		s.Waiting = "paused"
		return nil
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(r.c.StateDir, &fs); err != nil {
		return err
	}
	if fs.Bavail*uint64(fs.Bsize)/uint64(MiB) < uint64(r.c.LogLimitMiB)*2+64 {
		s.Waiting = "low disk space"
		return nil
	}
	if host.CPUBusy >= r.c.MaxCPUBusy {
		s.Waiting = "CPU busy"
		return nil
	}
	if host.MemoryPSI >= r.c.MaxMemoryPSI {
		s.Waiting = "memory pressure"
		return nil
	}
	used := map[string]bool{}
	var reserved, growth int64
	for id, running := range r.running {
		j := s.Entries[id].Job
		reserved += j.MemoryMiB
		current, err := r.backend.CgroupNumber(running.cgroup, "memory.current")
		if err != nil {
			return err
		}
		headroom := j.MemoryMiB - current/MiB
		if headroom > 0 {
			growth += headroom
		}
		for _, core := range running.cores {
			used[core.Key] = true
		}
	}
	for _, e := range domain.ScheduleOrder(s) {
		e.Reason = ""
		if e.Job.Cores > len(r.cores) || e.Job.MemoryMiB > r.c.MemoryMiB {
			e.Status, e.Reason, e.Finished = "rejected", "task exceeds pool capacity", time.Now().UTC()
			continue
		}
		if s.Cycle(e.Job.ID, map[string]bool{}, map[string]bool{}) {
			e.Status, e.Reason, e.Finished = "blocked", "dependency cycle", time.Now().UTC()
			continue
		}
		reason, failed := s.DependencyReason(e)
		if reason != "" {
			e.Reason = reason
			if failed || (r.c.ExitWhenIdle && strings.HasPrefix(reason, "missing dependency:")) {
				e.Status, e.Finished = "blocked", time.Now().UTC()
			}
			continue
		}
		if len(r.running) >= r.controller.Target {
			e.Reason = "parallel limit"
			continue
		}
		if reserved+e.Job.MemoryMiB > r.c.MemoryMiB {
			e.Reason = "memory reservation"
			continue
		}
		if host.AvailableMiB-r.c.SystemReserveMiB-growth < e.Job.MemoryMiB || ancestorFree-growth < e.Job.MemoryMiB {
			e.Reason, s.Waiting = "external memory shortage", "external memory shortage"
			continue
		}
		var free []Core
		unleased := 0
		for _, core := range r.cores {
			if !used[core.Key] {
				unleased++
			}
			quiet := true
			for _, cpu := range core.CPUs {
				load, known := host.CoreBusy[cpu]
				quiet = quiet && known && load < r.c.MaxCoreBusy
			}
			if !used[core.Key] && quiet {
				free = append(free, core)
			}
		}
		// Сначала менее загруженные ядра внутри одного NUMA-узла.
		sort.SliceStable(free, func(i, j int) bool {
			if free[i].NUMANode != free[j].NUMANode {
				return free[i].NUMANode < free[j].NUMANode
			}
			return host.CoreBusy[free[i].CPUs[0]] < host.CoreBusy[free[j].CPUs[0]]
		})
		if len(free) < e.Job.Cores {
			e.Reason = "physical cores busy"
			if unleased >= e.Job.Cores {
				e.Reason, s.Waiting = "external CPU load", "external CPU load"
			}
			continue
		}
		cores := free[:e.Job.Cores]
		for i := 0; i+e.Job.Cores <= len(free); i++ {
			if free[i].NUMANode == free[i+e.Job.Cores-1].NUMANode {
				cores = free[i : i+e.Job.Cores]
				break
			}
		}
		leases, err := r.lease(e.Job, cores)
		if err != nil {
			if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
				e.Reason = "named resource busy"
				owned := false
				for id := range r.running {
					for _, held := range s.Entries[id].Job.Locks {
						for _, want := range e.Job.Locks {
							owned = owned || held == want
						}
					}
					if e.Job.WorkspaceMode != "shared" && s.Entries[id].Job.Dir == e.Job.Dir {
						owned = true
					}
				}
				if !owned {
					s.Waiting = "external resource lock"
				}
				continue
			}
			return err
		}
		cg, fd, err := r.backend.CreateJobCgroup(r.pool, e.Job, cores)
		if err != nil {
			for _, f := range leases {
				f.Close()
			}
			return err
		}
		e.Status, e.Started, e.Cores = "running", time.Now().UTC(), cores
		e.Attempt++
		if err := r.backend.SaveState(s); err != nil {
			fd.Close()
			os.Remove(cg)
			for _, f := range leases {
				f.Close()
			}
			return err
		}
		jobCtx, cancel := context.WithCancel(ctx)
		r.running[e.Job.ID] = &Running{cancel: cancel, cores: cores, locks: leases, cgroup: cg}
		go r.backend.Execute(jobCtx, r.c, *e, cg, fd, resultPath(r.c, e), r.done)
		reserved += e.Job.MemoryMiB
		growth += e.Job.MemoryMiB
		for _, core := range cores {
			used[core.Key] = true
		}
		// Один запуск за наблюдение предотвращает одновременный всплеск нагрузки.
		break
	}
	return nil
}

func (r *Runner) lease(j Job, cores []Core) ([]*os.File, error) {
	var paths []string
	for _, core := range cores {
		paths = append(paths, filepath.Join(r.root, "core-"+strings.ReplaceAll(core.Key, ",", "_")))
	}
	for _, name := range j.Locks {
		paths = append(paths, filepath.Join(r.root, "resource-"+name))
	}
	if j.WorkspaceMode != "shared" {
		dir, err := filepath.EvalSymlinks(j.Dir)
		if err != nil {
			return nil, err
		}
		hash := sha256.Sum256([]byte(dir))
		paths = append(paths, filepath.Join(r.root, fmt.Sprintf("directory-%x", hash)))
	}
	var held []*os.File
	for _, path := range paths {
		f, err := r.backend.AcquireLock(path)
		if err != nil {
			for _, old := range held {
				old.Close()
			}
			return nil, err
		}
		held = append(held, f)
	}
	return held, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func resultPath(c Config, e *Entry) string {
	if e.Job.ResultFile != "" {
		return filepath.Join(e.Job.Dir, e.Job.ResultFile)
	}
	return filepath.Join(c.StateDir, "artifacts", e.Job.ID, fmt.Sprintf("attempt-%d", e.Attempt), "result.json")
}
