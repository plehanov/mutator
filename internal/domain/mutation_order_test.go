package domain

import (
	"fmt"
	"testing"
	"time"
)

func TestMutationScheduleOrderUsesHistoryWithinBatch(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	short := testMutationQueueEntry("short", "current", "mutation-short", now)
	unknown := testMutationQueueEntry("unknown", "current", "mutation-unknown", now.Add(time.Microsecond))
	long := testMutationQueueEntry("long", "current", "mutation-long", now.Add(2*time.Microsecond))
	other := testMutationQueueEntry("other", "other", "mutation-long", now.Add(3*time.Microsecond))
	s := &State{Entries: map[string]*Entry{"short": short, "unknown": unknown, "long": long, "other": other}}
	for _, sample := range []struct {
		profile string
		time    time.Duration
	}{{"mutation-short", time.Second}, {"mutation-long", 10 * time.Second}} {
		for i := range 3 {
			id := fmt.Sprintf("%s-history-%d", sample.profile, i)
			e := testMutationQueueEntry(id, "old", sample.profile, now.Add(-time.Hour))
			e.Status, e.Started, e.Finished = "succeeded", now.Add(-time.Hour), now.Add(-time.Hour).Add(sample.time)
			s.Entries[id] = e
		}
	}
	got := ScheduleOrder(s)
	if len(got) != 4 || got[0] != long || got[1] != unknown || got[2] != short || got[3] != other {
		t.Fatal(got)
	}
}

func testMutationQueueEntry(id, batch, profile string, submitted time.Time) *Entry {
	return &Entry{Job: Job{ID: id, Batch: batch, Profile: profile, Command: []string{"/bin/true"}}, RuntimeKey: profile, Status: "queued", Submitted: submitted}
}
