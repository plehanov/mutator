//go:build linux

package infrastructure

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

type cappedLog struct {
	mu        sync.Mutex
	f         *os.File
	remaining int64
	truncated bool
	err       error
}

func (l *cappedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(p)
	if int64(len(p)) > l.remaining {
		p = p[:l.remaining]
		l.truncated = true
	}
	if len(p) > 0 && l.err == nil {
		w, err := l.f.Write(p)
		l.remaining -= int64(w)
		if err != nil {
			l.err = err
		}
	}
	// Чтение продолжается после исчерпания квоты, чтобы не блокировать процесс.
	return n, nil
}

func environment(j Job, result string, cores []Core) []string {
	env := map[string]string{}
	for _, pair := range os.Environ() {
		k, v, ok := strings.Cut(pair, "=")
		if ok {
			env[k] = v
		}
	}
	for k, v := range j.Env {
		env[k] = v
	}
	// Число потоков рекомендательное; cpuset принудительно ограничивает CPU.
	threads := j.Threads
	if threads == 0 {
		threads = j.Cores
	}
	n := strconv.Itoa(threads)
	for _, key := range []string{"OMP_NUM_THREADS", "OPENBLAS_NUM_THREADS", "MKL_NUM_THREADS", "GOMAXPROCS"} {
		if _, explicit := j.Env[key]; !explicit {
			env[key] = n
		}
	}
	var cpus []int
	for _, core := range cores {
		cpus = append(cpus, core.CPUs...)
	}
	env["MUTATOR_JOB_ID"] = j.ID
	env["MUTATOR_RESULT_FILE"] = result
	env["MUTATOR_PHYSICAL_CORES"] = strconv.Itoa(j.Cores)
	env["MUTATOR_THREADS"] = n
	env["MUTATOR_MEMORY_MIB"] = strconv.FormatInt(j.MemoryMiB, 10)
	env["MUTATOR_CPUS"] = cpuString(cpus)
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+env[k])
	}
	return out
}

func executeJob(ctx context.Context, c Config, e Entry, cg string, fd *os.File, result string, done chan<- Outcome) {
	j := e.Job
	o := Outcome{ID: j.ID, Status: "failed", ExitCode: -1}
	defer func() {
		fd.Close()
		if err := killCgroup(cg); err != nil {
			o.CleanupError = err
		} else {
			if peak, err := cgNumber(cg, "memory.peak"); err == nil {
				o.PeakMiB = (peak + MiB - 1) / MiB
			}
			if stats, err := readText(filepath.Join(cg, "cpu.stat")); err == nil {
				for _, line := range strings.Split(stats, "\n") {
					var usage int64
					if _, err := fmt.Sscanf(line, "usage_usec %d", &usage); err == nil && usage >= 0 {
						o.CPUUsec = &usage
						break
					}
				}
			}
			events, err := readText(filepath.Join(cg, "memory.events"))
			if err == nil {
				for _, line := range strings.Split(events, "\n") {
					var n int64
					if _, err := fmt.Sscanf(line, "oom_kill %d", &n); err == nil && n > 0 {
						o.Status = "oom"
						o.Reason = "cgroup memory limit exceeded"
					}
				}
			}
			// Каталог удаляет планировщик после приёма события завершения.
			// До этого он ещё может читать memory.current для живой аренды.
		}
		done <- o
	}()
	logPath := filepath.Join(c.StateDir, "artifacts", j.ID, fmt.Sprintf("attempt-%d", e.Attempt), "output.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0700); err != nil {
		o.Reason = err.Error()
		return
	}
	if _, err := os.Lstat(result); err == nil || !os.IsNotExist(err) {
		o.Reason = "result file already exists or cannot be inspected; refusing stale results"
		return
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		o.Reason = err.Error()
		return
	}
	defer f.Close()
	log := &cappedLog{f: f, remaining: c.LogLimitMiB * MiB}
	command, env, err := resolveTools(c, j, result, e.Cores)
	if err != nil {
		o.Reason = err.Error()
		return
	}
	cmd := exec.Command(command[0], command[1:]...)
	if c.AffinityMode == "process" {
		exe, err := os.Executable()
		if err != nil {
			o.Reason = err.Error()
			return
		}
		cmd = exec.Command(exe, append([]string{"__exec"}, command...)...)
	}
	cmd.Dir = j.Dir
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = log, log
	// CLONE_INTO_CGROUP применяет ограничения до выполнения пользовательского кода.
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true, UseCgroupFD: true, CgroupFD: int(fd.Fd()),
	}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		o.Reason = "start (requires kernel CLONE_INTO_CGROUP and delegated permissions): " + err.Error()
		return
	}
	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	timer := time.NewTimer(time.Duration(j.TimeoutSec) * time.Second)
	defer timer.Stop()
	var waitErr error
	select {
	case waitErr = <-wait:
	case <-ctx.Done():
		o.Status, o.Reason = "cancelled", "cancelled or runner stopped"
		waitErr = terminate(cmd, cg, wait)
	case <-timer.C:
		o.Status, o.Reason = "timed_out", "timeout exceeded"
		waitErr = terminate(cmd, cg, wait)
	}
	o.ExitCode = cmd.ProcessState.ExitCode()
	log.mu.Lock()
	o.Truncated = log.truncated
	logErr := log.err
	log.mu.Unlock()
	if err := f.Sync(); logErr == nil {
		logErr = err
	}
	if o.Status == "cancelled" || o.Status == "timed_out" {
		return
	}
	if waitErr != nil {
		o.Reason = waitErr.Error()
		return
	}
	if logErr != nil {
		o.Reason = "log persistence failed: " + logErr.Error()
		return
	}
	if p, err := populated(cg); err != nil || p {
		o.Reason = "command exited but descendants remain; group is being killed"
		return
	}
	var resultData struct {
		Counts map[string]int64 `json:"counts"`
	}
	err = decodeFile(result, &resultData)
	if err != nil && (j.ResultFile != "" || !os.IsNotExist(err)) {
		o.Reason = "adapter result: " + err.Error()
		return
	}
	for k, v := range resultData.Counts {
		if !safeID.MatchString(k) || v < 0 {
			o.Reason = "invalid adapter counts"
			return
		}
	}
	o.Counts = resultData.Counts
	o.Status, o.Reason = "succeeded", ""
}

func terminate(cmd *exec.Cmd, cg string, wait <-chan error) error {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case err := <-wait:
		return err
	case <-timer.C:
		_ = cgWrite(cg, "cgroup.kill", "1")
		_ = cmd.Process.Kill()
		return <-wait
	}
}

func escapeTable(s string) string {
	s = strings.ReplaceAll(s, "|", "&#124;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	return strings.ReplaceAll(s, ">", "&gt;")
}

func resultPath(c Config, e *Entry) string {
	if e.Job.ResultFile != "" {
		return filepath.Join(e.Job.Dir, e.Job.ResultFile)
	}
	return filepath.Join(c.StateDir, "artifacts", e.Job.ID, fmt.Sprintf("attempt-%d", e.Attempt), "result.json")
}

func isBusyLock(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
