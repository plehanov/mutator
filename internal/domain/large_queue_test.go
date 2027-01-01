package domain

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func BenchmarkScheduleLargeHistory(b *testing.B) {
	s := &State{Entries: make(map[string]*Entry, 100100)}
	now := time.Now()
	for i := range 100100 {
		id := fmt.Sprintf("%06d", i)
		status := "succeeded"
		if i >= 100000 {
			status = "queued"
		}
		s.Entries[id] = &Entry{Job: Job{ID: id, Profile: "fixture"}, Status: status, Submitted: now.Add(time.Duration(i) * time.Microsecond)}
	}
	b.Run("sort-all-then-filter", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = slices.DeleteFunc(s.Ordered(), func(e *Entry) bool { return e.Status != "queued" })
		}
	})
	b.Run("queue-only", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			_ = ScheduleOrder(s)
		}
	})
}

func TestResourceHeuristicDoesNotRecommendAfterOOM(t *testing.T) {
	now := time.Now()
	s := &State{Entries: map[string]*Entry{}}
	for i := range 5 {
		id := fmt.Sprint(i)
		cpu := int64((i + 1) * 100)
		s.Entries[id] = &Entry{Job: Job{ID: id, Profile: "fixture"}, RuntimeKey: "key", Status: "succeeded",
			Started: now.Add(-time.Second), Finished: now, PeakMiB: int64((i + 1) * 16), CPUUsec: &cpu}
	}
	p := ExportHeuristics(s).Profiles[0]
	if p.MemorySamples != 5 || p.MemoryP95MiB != 80 || p.CPUSamples != 5 || p.CPUP75Usec != 400 || p.SuggestedMemoryMiB != 112 {
		t.Fatal(p)
	}
	s.Entries["oom"] = &Entry{Job: Job{ID: "oom", Profile: "fixture"}, RuntimeKey: "key", Status: "oom"}
	p = ExportHeuristics(s).Profiles[0]
	if p.OOMs != 1 || p.SuggestedMemoryMiB != 0 {
		t.Fatal(p)
	}
}
