package domain

import (
	"strings"
	"testing"
	"time"
)

func testJob(id string) Job {
	return Job{Version: 1, ID: id, Profile: "fixture-v1", Command: []string{"/usr/bin/true"}, Dir: "/tmp", Cores: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 10}
}

func TestValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Job)
	}{
		{"id", func(j *Job) { j.ID = "../escape" }},
		{"command", func(j *Job) { j.Command = []string{"bash"} }},
		{"memory", func(j *Job) { j.MemoryMiB = 0 }},
		{"self-dependency", func(j *Job) { j.DependsOn = []string{j.ID} }},
		{"duplicate-lock", func(j *Job) { j.Locks = []string{"x", "x"} }},
		{"result-escape", func(j *Job) { j.ResultFile = "../outside" }},
		{"env", func(j *Job) { j.Env = map[string]string{"X=Y": "z"} }},
		{"threads", func(j *Job) { j.Threads = -1 }},
		{"workspace", func(j *Job) { j.WorkspaceMode = "guess" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := testJob("a")
			tc.change(&j)
			if ValidateJob(j) == nil {
				t.Fatal("accepted invalid job")
			}
		})
	}
	j := testJob("ok")
	j.Command = []string{"@kotlinc"}
	if err := ValidateJob(j); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogNestedLabelsAndExclusions(t *testing.T) {
	a, b, c := testJob("a"), testJob("b"), testJob("c")
	a.Labels = map[string][]string{"screen": {"hud"}, "feature": {"wind"}}
	b.Labels = map[string][]string{"screen": {"hud"}, "feature": {"rifle"}}
	c.Labels = map[string][]string{"screen": {"settings"}, "feature": {"wind"}}
	cat := Catalog{Version: 1, Tests: []Job{a, b, c}, Groups: map[string]Selection{
		"hud":    {Match: map[string][]string{"screen": {"hud"}}},
		"nested": {Groups: []string{"hud"}, Tests: []string{"c"}, Exclude: []string{"b"}},
	}}
	jobs, err := ResolveCatalog(cat, Selection{Groups: []string{"nested"}}, "batch")
	if err != nil || len(jobs) != 2 {
		t.Fatalf("%v %v", jobs, err)
	}
	if jobs[0].ID != "batch.a" || jobs[1].ID != "batch.c" {
		t.Fatal(jobs)
	}
	jobs, err = ResolveCatalog(cat, Selection{Match: map[string][]string{"screen": {"hud"}, "feature": {"wind"}}}, "batch")
	if err != nil || len(jobs) != 1 || jobs[0].TestID != "a" {
		t.Fatal(jobs, err)
	}
}

func TestCatalogRejectsEmptyUnknownCycleAndMissingDependencies(t *testing.T) {
	a, b := testJob("a"), testJob("b")
	a.DependsOn = []string{"b"}
	cat := Catalog{Version: 1, Tests: []Job{a, b}}
	for _, sel := range []Selection{{}, {Groups: []string{"missing"}}, {Tests: []string{"a"}}, {Tests: []string{"b"}, Exclude: []string{"b"}}} {
		if _, err := ResolveCatalog(cat, sel, "b"); err == nil {
			t.Fatal("accepted bad selection", sel)
		}
	}
	cat.Groups = map[string]Selection{"x": {Groups: []string{"y"}}, "y": {Groups: []string{"x"}}}
	if _, err := ResolveCatalog(cat, Selection{Tests: []string{"b"}}, "b"); err == nil {
		t.Fatal("accepted group cycle")
	}
}

func TestControllerProbeRollbackAndCooldown(t *testing.T) {
	now := time.Now()
	c := NewController(1, 4, 10*time.Second, now)
	for i := 0; i < 5; i++ {
		c.Complete("same", true)
	}
	c.Update(now.Add(10*time.Second), false)
	if c.Target != 2 {
		t.Fatal(c)
	}
	for i := 0; i < 3; i++ {
		c.Complete("same", true)
	}
	c.Update(now.Add(20*time.Second), false)
	if c.Target != 1 || c.Cooldown != 2 {
		t.Fatal(c)
	}
	c.Update(now.Add(30*time.Second), false)
	if c.Target != 1 {
		t.Fatal("cooldown ignored")
	}
	c.Target = 3
	c.Update(now.Add(40*time.Second), true)
	if c.Target != 2 {
		t.Fatal("pressure ignored")
	}
}

func TestHeuristicsBoundedAndVersioned(t *testing.T) {
	now := time.Now()
	h := &Heuristics{Version: 1, Generated: now, HardwareKey: strings.Repeat("a", 64), RecommendedParallel: 12}
	if err := ValidateHeuristics(h, now); err != nil {
		t.Fatal(err)
	}
	if got := SeedParallel(h, h.HardwareKey, 1, 4, now); got != 3 {
		t.Fatal(got)
	}
	if got := SeedParallel(h, "different", 1, 4, now); got != 1 {
		t.Fatal(got)
	}
	h.Generated = now.Add(-8 * 24 * time.Hour)
	if got := SeedParallel(h, h.HardwareKey, 1, 4, now); got != 1 {
		t.Fatal(got)
	}
	h.Version = 99
	if ValidateHeuristics(h, now) == nil {
		t.Fatal("accepted unknown version")
	}
}

func TestHistoricalDataIsOverwrittenByFreshObservations(t *testing.T) {
	j := testJob("a")
	s := &State{Config: Config{}, HardwareKey: strings.Repeat("a", 64), Entries: map[string]*Entry{}}
	key := RuntimeKey(s.Config, j)
	s.Seed = &Heuristics{Generated: time.Now(), HardwareKey: s.HardwareKey, Profiles: []ProfileHint{{Key: key, Samples: 10000, DurationSec: 999}}}
	for i := 0; i < 40; i++ {
		id := string(rune('A' + i))
		s.Entries[id] = &Entry{Job: j, Status: "succeeded", Started: time.Now().Add(-time.Second), Finished: time.Now()}
	}
	values := HistoricalDurations(s)[key]
	if len(values) != 32 {
		t.Fatal(len(values))
	}
	for _, v := range values {
		if v > 2 {
			t.Fatal("old data retained", v)
		}
	}
}

func TestETASimulationAndMissingHistory(t *testing.T) {
	now := time.Now()
	s := &State{Config: Config{MaxParallel: 2, MemoryMiB: 128}, PhysicalCores: 2, Entries: map[string]*Entry{}}
	for _, id := range []string{"h1", "h2", "h3"} {
		s.Entries[id] = &Entry{Job: testJob(id), Status: "succeeded", Started: now.Add(-10 * time.Second), Finished: now}
	}
	a, b := testJob("a"), testJob("b")
	b.DependsOn = []string{"a"}
	s.Entries["a"] = &Entry{Job: a, Status: "queued"}
	s.Entries["b"] = &Entry{Job: b, Status: "queued"}
	e := EstimateBatch(s, "")
	if e.LowSec != 16 || e.HighSec != 30 {
		t.Fatal(e)
	}
	b.Profile = "unknown"
	s.Entries["b"].Job = b
	if e := EstimateBatch(s, ""); e.HighSec != 0 || !strings.Contains(e.Note, "insufficient") {
		t.Fatal(e)
	}
}

func TestDependencyCycleAndFailure(t *testing.T) {
	a, b := testJob("a"), testJob("b")
	a.DependsOn = []string{"b"}
	b.DependsOn = []string{"a"}
	s := &State{Entries: map[string]*Entry{"a": {Job: a, Status: "queued"}, "b": {Job: b, Status: "queued"}}}
	if !s.Cycle("a", map[string]bool{}, map[string]bool{}) {
		t.Fatal("cycle not found")
	}
	s.Entries["b"].Status = "failed"
	if _, failed := s.DependencyReason(s.Entries["a"]); !failed {
		t.Fatal("failed dependency ignored")
	}
}
