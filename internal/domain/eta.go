package domain

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// EstimateBatch моделирует общую очередь, включая конкурирующие пакеты.
// Диапазон эвристический: будущие отправки и внешние задержки не предсказываются.
func EstimateBatch(s *State, batch string) Estimate {
	history := HistoricalDurations(s)
	targets := 0
	for _, e := range s.Entries {
		if !terminal(e.Status) && (batch == "" || e.Job.Batch == batch) {
			targets++
		}
	}
	if targets == 0 {
		return Estimate{Note: "complete or no matching tasks"}
	}
	if s.Paused || s.Waiting == "CPU busy" || s.Waiting == "memory pressure" ||
		s.Waiting == "low disk space" || s.Waiting == "external memory shortage" ||
		s.Waiting == "external CPU load" || s.Waiting == "external resource lock" {
		return Estimate{Note: "unknown: external resource pressure or pause"}
	}
	type simulated struct {
		entry         *Entry
		duration      float64
		end           float64
		started, done bool
	}
	pending := map[string]*simulated{}
	for _, e := range s.Ordered() {
		if terminal(e.Status) {
			continue
		}
		samples := append([]float64(nil), history[EntryKey(s.Config, e)]...)
		if len(samples) < 3 {
			return Estimate{Note: fmt.Sprintf("insufficient history: profile %s needs 3 successes", e.Job.Profile)}
		}
		sort.Float64s(samples)
		d := samples[(len(samples)-1)*3/4]
		if e.Status == "running" {
			d -= time.Since(e.Started).Seconds()
		}
		if d < 1 {
			d = 1
		}
		pending[e.Job.ID] = &simulated{entry: e, duration: d, started: e.Status == "running", end: d}
	}
	capacity := s.PhysicalCores
	parallel := s.ParallelTarget
	if parallel < 1 {
		parallel = s.Config.MaxParallel
	}
	if capacity < 1 {
		return Estimate{Note: "unknown: pool CPU topology not available"}
	}
	var now, finish float64
	for step := 0; step < len(pending)*2+2; step++ {
		usedCPU, usedParallel := 0, 0
		var usedMem int64
		locks := map[string]bool{}
		for _, sim := range pending {
			if sim.started && !sim.done {
				if sim.end <= now {
					sim.done = true
					if batch == "" || sim.entry.Job.Batch == batch {
						finish = math.Max(finish, sim.end)
					}
					continue
				}
				j := sim.entry.Job
				usedCPU += j.Cores
				usedParallel++
				usedMem += j.MemoryMiB
				for _, lock := range j.Locks {
					locks[lock] = true
				}
			}
		}
		for _, e := range s.Ordered() {
			sim := pending[e.Job.ID]
			if sim == nil || sim.started || sim.done {
				continue
			}
			j := e.Job
			ready := usedCPU+j.Cores <= capacity && usedMem+j.MemoryMiB <= s.Config.MemoryMiB && usedParallel < parallel
			for _, lock := range j.Locks {
				ready = ready && !locks[lock]
			}
			for _, dep := range j.DependsOn {
				if ps := pending[dep]; ps != nil {
					ready = ready && ps.done
				} else {
					ready = ready && s.Entries[dep] != nil && s.Entries[dep].Status == "succeeded"
				}
			}
			if !ready {
				continue
			}
			sim.started, sim.end = true, now+sim.duration
			usedCPU += j.Cores
			usedMem += j.MemoryMiB
			usedParallel++
			for _, lock := range j.Locks {
				locks[lock] = true
			}
		}
		left, next := false, math.Inf(1)
		for _, sim := range pending {
			if !sim.done && (batch == "" || sim.entry.Job.Batch == batch) {
				left = true
			}
			if sim.started && !sim.done && sim.end < next {
				next = sim.end
			}
		}
		if !left {
			return Estimate{LowSec: int64(finish * .8), HighSec: int64(math.Ceil(finish * 1.5)),
				Note: "adaptive resource/dependency simulation; heuristic range, not a confidence interval"}
		}
		if math.IsInf(next, 1) {
			return Estimate{Note: "unknown: blocked dependencies or capacity"}
		}
		now = next
	}
	return Estimate{Note: "unknown: simulation did not converge"}
}
