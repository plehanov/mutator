//go:build linux

package infrastructure

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/plehanov/mutator/internal/domain"
)

type ExternalMutationRequest struct {
	Version    int                         `json:"version"`
	Batch      string                      `json:"batch"`
	Plan       domain.ExternalMutationPlan `json:"plan"`
	Mutants    []string                    `json:"mutants"`
	Threads    int                         `json:"threads"`
	ResultFile string                      `json:"result_file"`
	ReportFile string                      `json:"report_file"`
}

func LoadExternalMutationPlan(path string, selected []string, c Config) (domain.ExternalMutationPlan, error) {
	var p domain.ExternalMutationPlan
	if err := decodeFile(path, &p); err != nil {
		return p, err
	}
	if err := domain.ValidateExternalMutationPlan(p, selected); err != nil {
		return p, err
	}
	if !filepath.IsAbs(p.Dir) {
		p.Dir = filepath.Join(filepath.Dir(path), p.Dir)
	}
	var err error
	p.Dir, err = filepath.Abs(p.Dir)
	if err != nil {
		return p, err
	}
	r := p.Resources
	j := Job{Version: 1, ID: "external-mutants", Profile: "external-mutation-v1",
		Command: p.Command, Dir: p.Dir, Env: p.Env, Cores: r.Cores, Threads: r.Threads,
		MemoryMiB: r.MemoryMiB, Pids: r.Pids, TimeoutSec: r.TimeoutSec, Locks: p.Locks,
		WorkspaceMode: p.WorkspaceMode}
	p.Command, _, err = resolveTools(c, j, "", nil)
	return p, err
}

func ExecuteExternalMutation(path string, out io.Writer) (domain.ExternalMutationReport, error) {
	var request ExternalMutationRequest
	report := domain.ExternalMutationReport{Version: 1, EngineExit: -1,
		Counts: map[string]int64{}, Results: []domain.ExternalMutationItem{}}
	if err := decodeFile(path, &request); err != nil {
		return report, err
	}
	report.Selected = request.Mutants
	if request.Version != 1 || !domain.SafeID(request.Batch) || request.Threads < 1 ||
		!filepath.IsAbs(request.ResultFile) || !filepath.IsAbs(request.ReportFile) ||
		filepath.Dir(request.ResultFile) != filepath.Dir(path) ||
		filepath.Dir(request.ReportFile) != filepath.Dir(path) ||
		request.ResultFile == request.ReportFile || request.ResultFile == path || request.ReportFile == path {
		return report, errors.New("invalid external mutation request paths or version")
	}
	if err := domain.ValidateExternalMutationPlan(request.Plan, request.Mutants); err != nil {
		return report, err
	}
	if _, err := os.Lstat(request.ResultFile); !os.IsNotExist(err) {
		return report, errors.New("engine result already exists or cannot be inspected; refusing stale result")
	}
	if err := mutationWrite(filepath.Join(filepath.Dir(path), "started"), []byte("started\n"), 0600); err != nil {
		return report, errors.New("external invocation already started or cannot be marked; no automatic replay")
	}
	cmd := exec.Command(request.Plan.Command[0], request.Plan.Command[1:]...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = request.Plan.Dir, out, out
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "MUTATOR_RESULT_FILE=") && !strings.HasPrefix(value, "MUTATOR_ENGINE_REQUEST_FILE=") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "MUTATOR_ENGINE_REQUEST_FILE="+path)
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return report, err
		}
		report.EngineExit = exit.ExitCode()
	} else {
		report.EngineExit = 0
	}
	var result domain.ExternalEngineResult
	info, err := os.Lstat(request.ResultFile)
	if err != nil || !info.Mode().IsRegular() {
		return report, errors.New("engine did not publish a regular JSON result file")
	}
	if err := decodeFile(request.ResultFile, &result); err != nil {
		return report, err
	}
	return domain.InterpretExternalMutation(request.Mutants, result, report.EngineExit)
}
