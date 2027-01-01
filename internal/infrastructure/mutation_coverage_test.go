//go:build linux

package infrastructure

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func TestMutationCoveragePrioritizesGoAndKotlinWithoutDroppingTests(t *testing.T) {
	p, run := fixtureMutation(t)
	goFile := "logic.go"
	ktFile := "kotlin/sample/Logic.kt"
	for _, file := range []string{goFile, ktFile} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(p.Source, file)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p.Source, file), []byte("first\noriginal\nlast\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p.Include = []string{goFile, ktFile}
	p.Build = nil
	p.Tests = []domain.MutationTest{
		{ID: "fallback", Command: []string{"/bin/sh", "-c", `test "$(sed -n '2p' logic.go)" = original || exit 10`}, KillExitCodes: []int{10}},
		{ID: "go-check", Command: []string{"/bin/sh", "-c", `test "$(sed -n '2p' logic.go)" = original || exit 10`}, KillExitCodes: []int{10}},
		{ID: "kotlin-check", Command: []string{"/bin/sh", "-c", `test "$(sed -n '2p' kotlin/sample/Logic.kt)" = original || exit 10`}, KillExitCodes: []int{10}},
	}
	p.Mutants = []domain.Mutation{
		{ID: "go-change", Edits: []domain.MutationEdit{{Path: goFile, Before: "original", After: "changed"}}},
		{ID: "kotlin-change", Edits: []domain.MutationEdit{{Path: ktFile, Before: "original", After: "changed"}}},
	}
	dir := filepath.Dir(run)
	manifestPath := filepath.Join(dir, "coverage.json")
	manifest := coverageManifest{
		Version: 1, Sources: map[string]string{goFile: mutationHash([]byte("first\noriginal\nlast\n")), ktFile: mutationHash([]byte("first\noriginal\nlast\n"))},
		Reports: []coverageReport{
			{Test: "go-check", Format: "go-cover", Path: "go.out", StripPrefix: "example.com/demo"},
			{Test: "kotlin-check", Format: "jacoco", Path: "jacoco.xml", SourcePrefix: "kotlin"},
		},
	}
	for file, data := range map[string]string{
		"go.out":     "mode: set\nexample.com/demo/logic.go:2.1,2.9 1 1\n",
		"jacoco.xml": `<report name="fixture"><package name="sample"><sourcefile name="Logic.kt"><line nr="2" mi="0" ci="1"/></sourcefile></package></report>`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := atomicJSON(manifestPath, manifest); err != nil {
		t.Fatal(err)
	}
	selected := []string{"go-change", "kotlin-change"}
	prioritized, err := PrioritizeMutationCoverage(p, selected, manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(prioritized.Mutants[0].PriorityTests, []string{"go-check", "fallback", "kotlin-check"}) ||
		!slices.Equal(prioritized.Mutants[1].PriorityTests, []string{"kotlin-check", "fallback", "go-check"}) {
		t.Fatal(prioritized.Mutants)
	}
	if len(p.Mutants[0].PriorityTests) != 0 {
		t.Fatal("original plan changed")
	}
	control := runMutationControl(t, prioritized, selected, run)
	if !slices.Equal(control.TestsRun, []string{"fallback", "go-check", "kotlin-check"}) {
		t.Fatal(control)
	}
	for i, id := range selected {
		r, err := ExecuteMutation(run, id, io.Discard)
		if err != nil || r.Status != "killed" || !slices.Equal(r.TestsRun, prioritized.Mutants[i].PriorityTests[:1]) {
			t.Fatal(r, err)
		}
	}
	manifest.Sources[goFile] = strings.Repeat("0", 64)
	if err := atomicJSON(manifestPath, manifest); err != nil {
		t.Fatal(err)
	}
	prioritized, err = PrioritizeMutationCoverage(p, selected, manifestPath)
	if err != nil || len(prioritized.Mutants[0].PriorityTests) != 0 {
		t.Fatalf("stale coverage ordered tests: %+v %v", prioritized.Mutants[0], err)
	}
}

func TestMutationCoverageRejectsMalformedReports(t *testing.T) {
	discard := func(string, coverageSpan) {}
	if parseGoCoverage(strings.NewReader("mode: count\npkg/File.go:3.1,2.5 1 1\n"), discard) == nil {
		t.Fatal("reversed coverage range accepted")
	}
	if parseJacocoCoverage(strings.NewReader(`<report><package name="../escape"><sourcefile name="Logic.kt"><line nr="2" ci="1"/></sourcefile></package></report>`), discard) == nil {
		t.Fatal("unsafe JaCoCo package accepted")
	}
}
