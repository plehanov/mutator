//go:build linux

package adapters

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"github.com/plehanov/mutator/internal/domain"
	"github.com/plehanov/mutator/internal/infrastructure"
)

type poolWorkerRequest struct {
	Version      int                             `json:"version"`
	Action       string                          `json:"action"`
	Batch        string                          `json:"batch"`
	Task         domain.PoolTask                 `json:"task"`
	Probe        infrastructure.PoolProbeRequest `json:"probe"`
	SnapshotKey  string                          `json:"snapshot_key"`
	ToolchainKey string                          `json:"toolchain_key"`
}

type poolWorkerStatus struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	Log    string `json:"log,omitempty"`
}

func poolWorkerCLI(in io.Reader, out io.Writer) error {
	reader := &io.LimitedReader{R: in, N: (1 << 20) + 1}
	d := json.NewDecoder(reader)
	d.DisallowUnknownFields()
	var req poolWorkerRequest
	if err := d.Decode(&req); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF || reader.N == 0 {
		return errors.New("invalid or oversized stand task request")
	}
	jobID := req.Batch + "." + req.Task.ID
	if req.Version != 1 || !domain.SafeID(req.Batch) || !domain.SafeID(req.Task.ID) ||
		!domain.SafeID(jobID) || !safePoolPath(req.Probe.Workspace) || !safePoolPath(req.Probe.Source) {
		return errors.New("invalid stand task")
	}
	c, err := loadConfig(filepath.Join(req.Probe.Workspace, "configs", "host.json"))
	if err != nil {
		return err
	}
	status, err := handlePoolWorker(c, req, jobID)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(status)
}

func handlePoolWorker(c Config, req poolWorkerRequest, jobID string) (poolWorkerStatus, error) {
	sourceLease, err := infrastructure.AcquirePoolSourceLock(req.Probe.Source)
	if err != nil {
		return poolWorkerStatus{}, err
	}
	defer sourceLease.Close()
	if err := infrastructure.CheckPoolSourceWorkspace(req.Probe.Source, req.Probe.Workspace); err != nil {
		return poolWorkerStatus{}, err
	}
	box := filepath.Join(c.StateDir, "pool", "attempts", req.Batch)
	lease, err := (infrastructure.Backend{}).AcquireLock(filepath.Join(box, "attempt.lock"))
	if err != nil {
		return poolWorkerStatus{}, err
	}
	defer lease.Close()
	manifestPath := filepath.Join(c.StateDir, "batches", req.Batch+".json")
	fencePath := filepath.Join(box, "fenced.json")
	bindingPath := filepath.Join(box, "request.json")
	admissionPath := filepath.Join(box, "admission.json")
	publishedPath := filepath.Join(box, "published.json")

	var binding poolWorkerRequest
	bindingErr := decodeFile(bindingPath, &binding)
	if bindingErr != nil && !os.IsNotExist(bindingErr) {
		return poolWorkerStatus{}, bindingErr
	}
	// Action is not part of the immutable attempt identity.
	boundReq := req
	boundReq.Action = ""
	if bindingErr == nil {
		if !reflect.DeepEqual(binding, boundReq) {
			return poolWorkerStatus{}, errors.New("stand attempt is bound to different inputs")
		}
	}
	if _, err := os.Stat(fencePath); err == nil {
		return poolWorkerStatus{State: "fenced"}, nil
	} else if !os.IsNotExist(err) {
		return poolWorkerStatus{}, err
	}
	state, err := loadState(c.StateDir)
	if err == nil {
		if entry := state.Entries[jobID]; entry != nil {
			if bindingErr != nil {
				return poolWorkerStatus{}, errors.New("stand task lacks its persisted attempt binding")
			}
			result := poolWorkerStatus{State: entry.Status, Reason: entry.Reason}
			if entry.Attempt > 0 {
				result.Log = filepath.Join(c.StateDir, "artifacts", jobID, fmt.Sprintf("attempt-%d", entry.Attempt), "output.log")
			}
			return result, nil
		}
	} else if !os.IsNotExist(err) {
		return poolWorkerStatus{}, err
	}
	_, spoolErr := os.Stat(manifestPath)
	if spoolErr != nil && !os.IsNotExist(spoolErr) {
		return poolWorkerStatus{}, spoolErr
	}
	var admission BatchManifest
	admissionErr := decodeFile(admissionPath, &admission)
	if admissionErr != nil && !os.IsNotExist(admissionErr) {
		return poolWorkerStatus{}, admissionErr
	}
	if (spoolErr == nil || admissionErr == nil) && bindingErr != nil {
		return poolWorkerStatus{}, errors.New("stand batch exists without attempt binding")
	}
	_, publishedErr := os.Stat(publishedPath)
	if publishedErr != nil && !os.IsNotExist(publishedErr) {
		return poolWorkerStatus{}, publishedErr
	}
	if publishedErr == nil && spoolErr != nil {
		return poolWorkerStatus{}, errors.New("published stand batch is missing; restore state before recovery")
	}
	switch req.Action {
	case "status":
		if spoolErr == nil || admissionErr == nil {
			return poolWorkerStatus{State: "submitted"}, nil
		}
		return poolWorkerStatus{State: "not_submitted"}, nil
	case "fence":
		if spoolErr == nil || admissionErr == nil {
			return poolWorkerStatus{State: "submitted"}, nil
		}
		// Record the binding before the fence, so any future start must
		// check the same attempt and cannot race the absence proof.
		if err := publishSame(bindingPath, boundReq); err != nil {
			return poolWorkerStatus{}, err
		}
		if err := publishSame(fencePath, map[string]string{"batch": req.Batch}); err != nil {
			return poolWorkerStatus{}, err
		}
		return poolWorkerStatus{State: "fenced"}, nil
	case "start":
	default:
		return poolWorkerStatus{}, errors.New("invalid stand task action")
	}
	if spoolErr != nil {
		if len(req.Task.Inputs) != 0 && !slices.Equal(req.Probe.TaskInputs[req.Task.ID], req.Task.Inputs) {
			return poolWorkerStatus{}, errors.New("stand task inputs differ from probe")
		}
		node, err := infrastructure.ProbePoolNode(req.Probe, version)
		if err != nil {
			return poolWorkerStatus{}, err
		}
		snapshotKey := node.SnapshotKey
		if len(req.Task.Inputs) != 0 {
			snapshotKey = node.TaskSnapshots[req.Task.ID]
		}
		if snapshotKey != req.SnapshotKey || node.ToolchainKey != req.ToolchainKey ||
			(len(req.Task.Platforms) != 0 && !slices.Contains(req.Task.Platforms, node.Platform)) {
			return poolWorkerStatus{State: "not_submitted", Reason: "stand inputs changed since inventory"}, nil
		}
		if admissionErr != nil {
			var output bytes.Buffer
			err = CLI([]string{"validate", "--workspace", req.Probe.Workspace, "--test", req.Task.ID, "--batch", req.Batch}, &output)
			if err != nil {
				return poolWorkerStatus{State: "not_submitted", Reason: err.Error()}, nil
			}
			if err := json.Unmarshal(output.Bytes(), &admission); err != nil {
				return poolWorkerStatus{}, err
			}
		}
		if len(admission.Jobs) != 1 || admission.ID != req.Batch {
			return poolWorkerStatus{}, errors.New("pool execution requires exactly one resolved catalog task")
		}
		job := admission.Jobs[0]
		if job.ID != jobID || len(job.DependsOn) != 0 || job.Profile != req.Task.Profile ||
			job.Cores > req.Task.Cores || job.MemoryMiB > req.Task.MemoryMiB {
			return poolWorkerStatus{State: "not_submitted", Reason: "catalog task differs from pool profile, dependencies or limits"}, nil
		}
		source, err := filepath.EvalSymlinks(req.Probe.Source)
		if err != nil {
			return poolWorkerStatus{}, err
		}
		dir, err := filepath.EvalSymlinks(job.Dir)
		if err != nil {
			return poolWorkerStatus{}, err
		}
		if !domain.Within(source, dir) {
			return poolWorkerStatus{State: "not_submitted", Reason: "catalog working directory is outside the verified source"}, nil
		}
		if err := publishSame(bindingPath, boundReq); err != nil {
			return poolWorkerStatus{}, err
		}
		// Commit the exact job before publishing the spool entry. Once
		// committed, this attempt can only recover on the original stand.
		if admissionErr != nil {
			if err := publishSame(admissionPath, admission); err != nil {
				return poolWorkerStatus{}, err
			}
		}
		if err := publishSame(manifestPath, admission); err != nil {
			return poolWorkerStatus{}, err
		}
	}
	if publishedErr != nil {
		if err := publishSame(publishedPath, map[string]string{"batch": req.Batch}); err != nil {
			return poolWorkerStatus{}, err
		}
	}
	active, err := poolActive(c.StateDir)
	if err != nil {
		return poolWorkerStatus{State: "submitted", Reason: err.Error()}, nil
	}
	if !active {
		workspace, _ := json.Marshal(req.Probe.Workspace)
		if _, err := callMCP("mutator_run", map[string]json.RawMessage{"workspace": workspace}); err != nil {
			return poolWorkerStatus{State: "submitted", Reason: err.Error()}, nil
		}
	}
	return poolWorkerStatus{State: "submitted"}, nil
}
