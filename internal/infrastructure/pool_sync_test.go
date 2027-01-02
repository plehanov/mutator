//go:build linux

package infrastructure

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func deploymentFixture(t *testing.T) (string, PoolSyncRequest) {
	t.Helper()
	base := t.TempDir()
	local := filepath.Join(base, "local")
	if err := os.MkdirAll(filepath.Join(local, "tests"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(local, "tests", "run.sh"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	m, err := CollectPoolDeployment(local, "sample", []string{"tests"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Workspace = filepath.Join(base, "checks")
	return local, PoolSyncRequest{Version: 1, Action: "sync", Dataset: m.Dataset,
		Source: filepath.Join(base, "remote"), Workspace: m.Workspace, Manifest: m}
}

func receiveDeployment(t *testing.T, local string, req PoolSyncRequest) (PoolSyncResult, error) {
	t.Helper()
	var wire bytes.Buffer
	if req.Action == "sync" && !req.DryRun {
		if err := WritePoolDeployment(&wire, local, req); err != nil {
			t.Fatal(err)
		}
	} else if err := json.NewEncoder(&wire).Encode(req); err != nil {
		t.Fatal(err)
	}
	return ReceivePoolDeployment(&wire, func(PoolSyncRequest) (io.Closer, error) {
		return io.NopCloser(strings.NewReader("")), nil
	})
}

func TestPoolDeploymentSyncUpdateAndClean(t *testing.T) {
	local, req := deploymentFixture(t)
	req.DryRun = true
	r, err := receiveDeployment(t, local, req)
	if err != nil || r.State != "needs_sync" {
		t.Fatalf("dry run: %+v %v", r, err)
	}
	if _, err := os.Stat(req.Source); !os.IsNotExist(err) {
		t.Fatal("dry run created source")
	}
	req.DryRun = false
	r, err = receiveDeployment(t, local, req)
	if err != nil || r.State != "synced" {
		t.Fatalf("sync: %+v %v", r, err)
	}
	r, err = receiveDeployment(t, local, req)
	if err != nil || r.State != "unchanged" {
		t.Fatalf("repeat: %+v %v", r, err)
	}
	if err := CheckPoolSourceWorkspace(req.Source, req.Workspace+"-other"); err == nil {
		t.Fatal("allowed another workspace")
	}
	if err := os.WriteFile(filepath.Join(local, "tests", "run.sh"), []byte("new bytes"), 0700); err != nil {
		t.Fatal(err)
	}
	m, err := CollectPoolDeployment(local, req.Dataset, []string{"tests"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.Workspace = req.Workspace
	req.Manifest = m
	r, err = receiveDeployment(t, local, req)
	if err != nil || r.State != "synced" {
		t.Fatalf("update: %+v %v", r, err)
	}
	b, err := os.ReadFile(filepath.Join(req.Source, "tests", "run.sh"))
	if err != nil || string(b) != "new bytes" {
		t.Fatalf("updated bytes: %q %v", b, err)
	}
	req.Action, req.DryRun = "clean", true
	r, err = receiveDeployment(t, local, req)
	if err != nil || r.State != "would_clean" {
		t.Fatalf("clean preview: %+v %v", r, err)
	}
	req.DryRun = false
	r, err = receiveDeployment(t, local, req)
	if err != nil || r.State != "cleaned" {
		t.Fatalf("clean: %+v %v", r, err)
	}
	r, err = receiveDeployment(t, local, req)
	if err != nil || r.State != "absent" {
		t.Fatalf("repeat clean: %+v %v", r, err)
	}
}

func TestPoolDeploymentRefusesUnownedOrModifiedData(t *testing.T) {
	for _, kind := range []string{"unmanaged", "changed", "extra", "empty-dir", "excluded", "metadata", "symlink", "wrong-dataset", "wrong-workspace"} {
		t.Run(kind, func(t *testing.T) {
			local, req := deploymentFixture(t)
			if kind == "unmanaged" {
				if err := os.MkdirAll(req.Source, 0700); err != nil {
					t.Fatal(err)
				}
			} else if _, err := receiveDeployment(t, local, req); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "changed":
				os.WriteFile(filepath.Join(req.Source, "tests", "run.sh"), []byte("operator edit"), 0700)
			case "extra":
				os.WriteFile(filepath.Join(req.Source, "private.txt"), []byte("keep"), 0600)
			case "empty-dir":
				os.Mkdir(filepath.Join(req.Source, "private"), 0700)
			case "excluded":
				os.Mkdir(filepath.Join(req.Source, ".git"), 0700)
			case "metadata":
				os.WriteFile(filepath.Join(req.Source, ".mutator", "private.txt"), []byte("keep"), 0600)
			case "symlink":
				os.Symlink(local, filepath.Join(req.Source, "link"))
			case "wrong-dataset":
				req.Dataset = "other"
			case "wrong-workspace":
				req.Workspace += "-other"
			}
			req.Action = "clean"
			if _, err := receiveDeployment(t, local, req); err == nil {
				t.Fatalf("clean allowed %s", kind)
			}
			if _, err := os.Stat(req.Source); err != nil {
				t.Fatal("source removed after rejected clean:", err)
			}
		})
	}
}

func TestPoolDeploymentRejectsInvalidStreamsAndRetainsOldSnapshot(t *testing.T) {
	for _, kind := range []string{"truncated", "wrong-hash", "traversal", "symlink", "extra-entry"} {
		t.Run(kind, func(t *testing.T) {
			local, req := deploymentFixture(t)
			if _, err := receiveDeployment(t, local, req); err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(filepath.Join(req.Source, "tests", "run.sh"))
			if err != nil {
				t.Fatal(err)
			}
			req.Manifest.Files[0].Hash = strings.Repeat("a", 64)
			req.Manifest.Bytes = 3
			var wire bytes.Buffer
			json.NewEncoder(&wire).Encode(req)
			tw := tar.NewWriter(&wire)
			h := &tar.Header{Name: req.Manifest.Files[0].Path, Mode: int64(req.Manifest.Files[0].Mode), Size: 3, Typeflag: tar.TypeReg}
			switch kind {
			case "traversal":
				h.Name = "../escape"
			case "symlink":
				h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, "/etc/passwd", 0
			case "extra-entry":
				req.Manifest.Files[0].Hash = mutationHash([]byte("new"))
				wire.Reset()
				json.NewEncoder(&wire).Encode(req)
				tw = tar.NewWriter(&wire)
			}
			if kind != "truncated" {
				tw.WriteHeader(h)
				tw.Write([]byte("new"))
				if kind == "extra-entry" {
					tw.WriteHeader(&tar.Header{Name: "other", Typeflag: tar.TypeReg, Size: 0, Mode: 0600})
				}
				tw.Close()
			}
			_, err = ReceivePoolDeployment(&wire, func(PoolSyncRequest) (io.Closer, error) {
				return io.NopCloser(strings.NewReader("")), nil
			})
			if err == nil {
				t.Fatal("invalid stream accepted")
			}
			got, err := os.ReadFile(filepath.Join(req.Source, "tests", "run.sh"))
			if err != nil || !bytes.Equal(original, got) {
				t.Fatalf("old snapshot corrupted: %q %v", got, err)
			}
			stages, _ := filepath.Glob(filepath.Join(filepath.Dir(req.Source), ".mutator-stage-*"))
			if len(stages) != 0 {
				t.Fatalf("abandoned stages: %v", stages)
			}
		})
	}
}

func TestPoolDeploymentSourceLockAndBackupBlockChanges(t *testing.T) {
	local, req := deploymentFixture(t)
	lease, err := AcquirePoolSourceLock(req.Source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := receiveDeployment(t, local, req); err == nil {
		t.Fatal("deployment ignored source lock")
	}
	lease.Close()
	backup := filepath.Join(filepath.Dir(req.Source), ".mutator-backup-"+filepath.Base(req.Source))
	if err := os.Mkdir(backup, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := receiveDeployment(t, local, req); err == nil {
		t.Fatal("deployment ignored a previous interrupted transaction")
	}
}
