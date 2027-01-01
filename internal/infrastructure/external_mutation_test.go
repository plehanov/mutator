//go:build linux

package infrastructure

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func TestExternalEngineHelper(t *testing.T) {
	if os.Getenv("MUTATOR_TEST_EXTERNAL_HELPER") != "1" {
		return
	}
	b, err := os.ReadFile(os.Getenv("MUTATOR_ENGINE_REQUEST_FILE"))
	if err != nil {
		os.Exit(90)
	}
	var request ExternalMutationRequest
	if json.Unmarshal(b, &request) != nil || len(request.Mutants) != 2 {
		os.Exit(91)
	}
	if os.Getenv("MUTATOR_RESULT_FILE") != "" {
		os.Exit(92)
	}
	mode := os.Getenv("MUTATOR_TEST_EXTERNAL_CASE")
	if mode == "missing" {
		os.Exit(0)
	}
	result := domain.ExternalEngineResult{Version: 1, Control: "passed", Results: []domain.ExternalMutationItem{
		{ID: request.Mutants[0], Status: "killed"}, {ID: request.Mutants[1], Status: "equivalent"},
	}}
	exit := 0
	switch mode {
	case "survivor":
		result.Results[1].Status, exit = "survived", 1
	case "control":
		result.Control, result.Results, exit = "failed", nil, 1
	case "extra":
		result.Results = append(result.Results, domain.ExternalMutationItem{ID: "unrequested", Status: "killed"})
	case "bad-exit":
		exit = 2
	}
	encoded, _ := json.Marshal(result)
	if os.WriteFile(request.ResultFile, encoded, 0600) != nil {
		os.Exit(93)
	}
	os.Exit(exit)
}

func TestExternalAdapterDoesNotInferKillsFromProcessExit(t *testing.T) {
	for _, mode := range []string{"success", "survivor", "control", "extra", "bad-exit", "missing"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			request := ExternalMutationRequest{Version: 1, Batch: "batch",
				Plan: domain.ExternalMutationPlan{Version: 1, Command: []string{os.Args[0], "-test.run=^TestExternalEngineHelper$"},
					Dir: root, SourcePolicy: "engine_managed",
					Resources: domain.MutationResources{Cores: 1, Threads: 1, MemoryMiB: 64, Pids: 32, TimeoutSec: 10}},
				Mutants: []string{"change-a", "change-b"}, Threads: 1,
				ResultFile: filepath.Join(root, "engine-result.json"), ReportFile: filepath.Join(root, "report.json")}
			path := filepath.Join(root, "request.json")
			if err := atomicJSON(path, request); err != nil {
				t.Fatal(err)
			}
			t.Setenv("MUTATOR_TEST_EXTERNAL_HELPER", "1")
			t.Setenv("MUTATOR_TEST_EXTERNAL_CASE", mode)
			t.Setenv("MUTATOR_RESULT_FILE", filepath.Join(root, "must-not-be-passed.json"))
			report, err := ExecuteExternalMutation(path, io.Discard)
			valid := mode == "success" || mode == "survivor" || mode == "control"
			if (err == nil) != valid {
				t.Fatalf("%s: %+v %v", mode, report, err)
			}
			if valid && report.Success != (mode == "success") {
				t.Fatalf("%s: wrong success %+v", mode, report)
			}
			if _, err := ExecuteExternalMutation(path, io.Discard); err == nil {
				t.Fatal("external engine replay accepted")
			}
		})
	}
}
