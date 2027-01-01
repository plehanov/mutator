package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"time"
)

type ProfileHint struct {
	Key                string  `json:"key"`
	Profile            string  `json:"profile"`
	Samples            int     `json:"samples"`
	DurationSec        float64 `json:"duration_sec"`
	PeakMiB            int64   `json:"peak_mib"`
	MemorySamples      int     `json:"memory_samples,omitempty"`
	MemoryP95MiB       int64   `json:"memory_p95_mib,omitempty"`
	CPUSamples         int     `json:"cpu_samples,omitempty"`
	CPUP75Usec         int64   `json:"cpu_p75_usec,omitempty"`
	OOMs               int     `json:"ooms,omitempty"`
	SuggestedMemoryMiB int64   `json:"suggested_memory_mib,omitempty"`
}

type Heuristics struct {
	Version             int           `json:"version"`
	Generated           time.Time     `json:"generated"`
	HardwareKey         string        `json:"hardware_key"`
	RecommendedParallel int           `json:"recommended_parallel"`
	Profiles            []ProfileHint `json:"profiles"`
}

// RuntimeKey намеренно не включает аргументы теста: однородность и версию
// профиля задаёт клиент. Смена ресурсов и настроек инструментов меняет ключ.
func RuntimeKey(c Config, j Job) string {
	data := struct {
		Profile, Command, Toolchain string
		Cores, Threads              int
		MemoryMiB                   int64
		Env                         map[string]string
		Tools                       Toolchain
		Named                       Toolchain
	}{j.Profile, j.Command[0], j.Toolchain, j.Cores, j.Threads, j.MemoryMiB, j.Env, EffectiveTools(c, j), Toolchain{}}
	b, _ := json.Marshal(data)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func ValidateHeuristics(h *Heuristics, now time.Time) error {
	if h == nil {
		return nil
	}
	if h.Version != 1 || h.Generated.IsZero() || h.Generated.After(now.Add(5*time.Minute)) ||
		h.RecommendedParallel < 1 || h.RecommendedParallel > 4096 || len(h.Profiles) > 10000 {
		return errors.New("invalid heuristics version, timestamp or parallelism")
	}
	if _, err := hex.DecodeString(h.HardwareKey); err != nil || len(h.HardwareKey) != 64 {
		return errors.New("invalid hardware key")
	}
	seen := map[string]bool{}
	for _, p := range h.Profiles {
		if _, err := hex.DecodeString(p.Key); err != nil || len(p.Key) != 64 || seen[p.Key] || !SafeID(p.Profile) ||
			p.Samples < 1 || p.DurationSec <= 0 || math.IsNaN(p.DurationSec) || math.IsInf(p.DurationSec, 0) ||
			p.DurationSec > 365*86400 || p.PeakMiB < 0 || p.PeakMiB > 1<<40 ||
			p.MemorySamples < 0 || p.MemorySamples > 32 || p.CPUSamples < 0 || p.CPUSamples > 32 ||
			p.MemoryP95MiB < 0 || p.MemoryP95MiB > p.PeakMiB || p.CPUP75Usec < 0 || p.OOMs < 0 ||
			p.SuggestedMemoryMiB < 0 || p.SuggestedMemoryMiB > 1<<40 {
			return errors.New("invalid profile heuristic")
		}
		seen[p.Key] = true
	}
	return nil
}

func SeedParallel(h *Heuristics, hardware string, initial, ceiling int, now time.Time) int {
	if h == nil || h.HardwareKey != hardware || now.Sub(h.Generated) > 7*24*time.Hour {
		return initial
	}
	n := h.RecommendedParallel
	if n > ceiling {
		n = ceiling
	}
	// Начальная ступень ниже рекомендации оставляет запас для изменившейся нагрузки.
	if n > 1 {
		n--
	}
	if n < 1 {
		n = 1
	}
	return n
}

func HistoricalDurations(s *State) map[string][]float64 {
	return historicalDurations(s, successfulHistory(s))
}

func successfulHistory(s *State) []*Entry {
	var completed []*Entry
	for _, e := range s.Entries {
		if e.Status == "succeeded" && !e.Started.IsZero() && e.Finished.After(e.Started) {
			completed = append(completed, e)
		}
	}
	sort.Slice(completed, func(i, j int) bool {
		if completed[i].Finished.Equal(completed[j].Finished) {
			return completed[i].Job.ID < completed[j].Job.ID
		}
		return completed[i].Finished.Before(completed[j].Finished)
	})
	return completed
}

func historicalDurations(s *State, completed []*Entry) map[string][]float64 {
	out := map[string][]float64{}
	if h := s.Seed; h != nil && time.Since(h.Generated) < 30*24*time.Hour {
		for _, p := range h.Profiles {
			weight := 1
			if h.HardwareKey == s.HardwareKey && time.Since(h.Generated) < 7*24*time.Hour {
				weight = 3
			}
			if p.Samples < weight {
				weight = p.Samples
			}
			for i := 0; i < weight; i++ {
				out[p.Key] = append(out[p.Key], p.DurationSec)
			}
		}
	}
	for _, e := range completed {
		key := EntryKey(s.Config, e)
		out[key] = append(out[key], e.Finished.Sub(e.Started).Seconds())
		if len(out[key]) > 32 {
			out[key] = out[key][len(out[key])-32:]
		}
	}
	return out
}

func ExportHeuristics(s *State) Heuristics {
	h := Heuristics{Version: 1, Generated: time.Now().UTC(), HardwareKey: s.HardwareKey, RecommendedParallel: s.ParallelTarget}
	if h.RecommendedParallel < 1 {
		h.RecommendedParallel = s.Config.InitialParallel
	}
	profiles := map[string]string{}
	peaks := map[string]int64{}
	ooms := map[string]int{}
	for _, e := range s.Entries {
		key := EntryKey(s.Config, e)
		profiles[key] = e.Job.Profile
		if e.PeakMiB > peaks[key] {
			peaks[key] = e.PeakMiB
		}
		if e.Status == "oom" {
			ooms[key]++
		}
	}
	completed := successfulHistory(s)
	resources := resourceHistory(s, completed)
	for key, values := range historicalDurations(s, completed) {
		profile, exists := profiles[key]
		if !exists || len(values) == 0 {
			continue
		}
		sort.Float64s(values)
		hint := ProfileHint{Key: key, Profile: profile, Samples: len(values), DurationSec: values[(len(values)-1)*3/4], PeakMiB: peaks[key], OOMs: ooms[key]}
		points := resources[key]
		if points != nil {
			sort.Slice(points.memory, func(i, j int) bool { return points.memory[i] < points.memory[j] })
			sort.Slice(points.cpu, func(i, j int) bool { return points.cpu[i] < points.cpu[j] })
			hint.MemorySamples, hint.CPUSamples = len(points.memory), len(points.cpu)
			if hint.MemorySamples > 0 {
				hint.MemoryP95MiB = points.memory[(95*hint.MemorySamples+99)/100-1]
				peak := points.memory[hint.MemorySamples-1]
				if hint.MemorySamples >= 5 && hint.OOMs == 0 && peak <= 1<<39 {
					// Observed maximum plus 25%, rounded up to 16 MiB.
					hint.SuggestedMemoryMiB = ((peak*5 + 63) / 64) * 16
				}
			}
			if hint.CPUSamples > 0 {
				hint.CPUP75Usec = points.cpu[(75*hint.CPUSamples+99)/100-1]
			}
		}
		h.Profiles = append(h.Profiles, hint)
	}
	sort.Slice(h.Profiles, func(i, j int) bool { return h.Profiles[i].Key < h.Profiles[j].Key })
	return h
}

type profileResourceSamples struct {
	memory, cpu []int64
}

func resourceHistory(s *State, completed []*Entry) map[string]*profileResourceSamples {
	out := map[string]*profileResourceSamples{}
	for i := len(completed) - 1; i >= 0; i-- {
		e := completed[i]
		key := EntryKey(s.Config, e)
		samples := out[key]
		if samples == nil {
			samples = &profileResourceSamples{}
			out[key] = samples
		}
		if e.PeakMiB > 0 && len(samples.memory) < 32 {
			samples.memory = append(samples.memory, e.PeakMiB)
		}
		if e.CPUUsec != nil && *e.CPUUsec >= 0 && len(samples.cpu) < 32 {
			samples.cpu = append(samples.cpu, *e.CPUUsec)
		}
	}
	return out
}

func EntryKey(c Config, e *Entry) string {
	if e.RuntimeKey != "" {
		return e.RuntimeKey
	}
	return RuntimeKey(c, e.Job)
}

func EffectiveTools(c Config, j Job) Toolchain {
	if j.Tools != nil {
		return *j.Tools
	}
	t := Toolchain{Executables: map[string]string{}, Env: map[string]string{}}
	for _, src := range []Toolchain{c.Tools, c.Toolchains[j.Toolchain]} {
		for k, v := range src.Executables {
			t.Executables[k] = v
		}
		for k, v := range src.Env {
			t.Env[k] = v
		}
		t.PathDirs = append(t.PathDirs, src.PathDirs...)
	}
	return t
}
