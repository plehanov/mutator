//go:build linux

package infrastructure

import (
	"archive/tar"
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"syscall"

	"github.com/plehanov/mutator/internal/domain"
)

const poolSyncMarker = ".mutator/deployment.json"

// PoolDeployment binds a private source directory to one explicitly named dataset.
type PoolDeployment struct {
	Version   int            `json:"version"`
	Dataset   string         `json:"dataset"`
	Workspace string         `json:"workspace,omitempty"`
	Bytes     int64          `json:"bytes"`
	Files     []MutationFile `json:"files"`
}

type PoolSyncRequest struct {
	Version   int            `json:"version"`
	Action    string         `json:"action"`
	Source    string         `json:"source"`
	Workspace string         `json:"workspace"`
	Dataset   string         `json:"dataset"`
	DryRun    bool           `json:"dry_run,omitempty"`
	Manifest  PoolDeployment `json:"manifest"`
}

type PoolSyncResult struct {
	Platform string `json:"platform"`
	State    string `json:"state"`
	Files    int    `json:"files"`
}

// CollectPoolDeployment uses exactly the snapshot path and size restrictions
// used by inventory. It does not collect host configs or tool installations.
func CollectPoolDeployment(source, dataset string, include, exclude []string) (PoolDeployment, error) {
	m := PoolDeployment{Version: 1, Dataset: dataset}
	if !domain.SafeID(dataset) || !filepath.IsAbs(source) {
		return m, errors.New("deployment requires an absolute local source and a safe dataset ID")
	}
	for _, path := range append(append([]string{}, include...), exclude...) {
		if !domain.MutationRelativePath(path) {
			return m, fmt.Errorf("unsafe deployment selection: %q", path)
		}
	}
	var err error
	m.Files, err = mutationCollect(domain.MutationPlan{Source: source, Include: include, Exclude: exclude})
	if err != nil {
		return m, err
	}
	for _, file := range m.Files {
		b, mode, err := mutationRead(source, file.Path)
		if err != nil {
			return m, err
		}
		if mutationHash(b) != file.Hash || mode != file.Mode {
			return m, errors.New("local deployment selection changed during scan")
		}
		m.Bytes += int64(len(b))
	}
	return m, err
}

// WritePoolDeployment streams only regular files, rechecking their recorded
// hashes so that an edited local source cannot silently change the deployment.
func WritePoolDeployment(out io.Writer, source string, req PoolSyncRequest) error {
	if err := json.NewEncoder(out).Encode(req); err != nil {
		return err
	}
	tw := tar.NewWriter(out)
	for _, f := range req.Manifest.Files {
		b, mode, err := mutationRead(source, f.Path)
		if err != nil {
			return err
		}
		if mutationHash(b) != f.Hash || mode != f.Mode {
			return fmt.Errorf("local source changed: %s", f.Path)
		}
		if err := tw.WriteHeader(&tar.Header{Name: f.Path, Mode: int64(f.Mode), Size: int64(len(b)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		if _, err := tw.Write(b); err != nil {
			return err
		}
	}
	return tw.Close()
}

// AcquirePoolSourceLock serializes admission and deployments of the same source,
// including admissions through other workspaces. Parent directories must exist.
func AcquirePoolSourceLock(source string) (*os.File, error) {
	if !filepath.IsAbs(source) || filepath.Clean(source) == "/" {
		return nil, errors.New("invalid deployment source")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(source))
	if err != nil {
		return nil, err
	}
	return acquireLock(filepath.Join(parent, ".mutator-source-"+mutationHash([]byte(filepath.Base(source)))+".lock"))
}

// ReceivePoolDeployment accepts a bounded JSON line followed by a tar stream.
// guard must exclude runners and reject unfinished work; its lease is retained
// for the entire transaction. No arbitrary SSH commands or tar executables run.
func ReceivePoolDeployment(in io.Reader, guard func(PoolSyncRequest) (io.Closer, error)) (PoolSyncResult, error) {
	result := PoolSyncResult{Platform: runtime.GOOS + "/" + runtime.GOARCH}
	br := bufio.NewReaderSize(in, 2<<20)
	line, err := br.ReadSlice('\n')
	if err != nil {
		return result, errors.New("deployment header must be a JSON line below 2 MiB")
	}
	var req PoolSyncRequest
	d := json.NewDecoder(strings.NewReader(string(line)))
	d.DisallowUnknownFields()
	if err := d.Decode(&req); err != nil {
		return result, err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return result, errors.New("unexpected data after deployment header")
	}
	if req.Version != 1 || !domain.SafeID(req.Dataset) || !filepath.IsAbs(req.Source) ||
		filepath.Clean(req.Source) == "/" || req.Source != filepath.Clean(req.Source) ||
		!filepath.IsAbs(req.Workspace) || domain.Within(req.Source, req.Workspace) ||
		domain.Within(req.Workspace, req.Source) {
		return result, errors.New("deployment requires a dataset and disjoint absolute source/workspace paths")
	}
	switch req.Action {
	case "info":
		result.State = "available"
		return result, nil
	case "check", "sync", "clean":
	default:
		return result, errors.New("invalid deployment action")
	}
	lease, err := AcquirePoolSourceLock(req.Source)
	if err != nil {
		return result, err
	}
	defer lease.Close()
	guardLease, err := guard(req)
	if err != nil {
		return result, err
	}
	defer guardLease.Close()
	parent, err := os.OpenRoot(filepath.Dir(req.Source))
	if err != nil {
		return result, err
	}
	defer parent.Close()
	name := filepath.Base(req.Source)
	backup := ".mutator-backup-" + name
	if _, err := parent.Lstat(backup); err == nil || !os.IsNotExist(err) {
		return result, errors.New("previous deployment backup exists; restore or inspect it before proceeding")
	}
	old, exists, err := poolOwnedDeployment(parent, name, req.Dataset, req.Workspace)
	if err != nil {
		return result, err
	}
	result.Files = len(old.Files)
	if req.Action == "clean" {
		if !exists {
			result.State = "absent"
			return result, nil
		}
		result.State = "would_clean"
		if !req.DryRun {
			if err := parent.RemoveAll(name); err != nil {
				return result, err
			}
			result.State = "cleaned"
		}
		return result, nil
	}
	if req.Manifest.Version != 1 || req.Manifest.Dataset != req.Dataset || req.Manifest.Workspace != req.Workspace ||
		req.Manifest.Bytes < 0 || req.Manifest.Bytes > 256*domain.MiB ||
		len(req.Manifest.Files) == 0 || len(req.Manifest.Files) > 20000 {
		return result, errors.New("invalid deployment manifest")
	}
	seen := map[string]bool{}
	for _, f := range req.Manifest.Files {
		if !domain.MutationRelativePath(f.Path) || mutationExcluded(f.Path, nil) ||
			seen[f.Path] || len(f.Hash) != 64 || f.Mode & ^os.FileMode(0777) != 0 {
			return result, fmt.Errorf("invalid deployment file %q", f.Path)
		}
		seen[f.Path] = true
	}
	result.Files = len(req.Manifest.Files)
	if exists && reflect.DeepEqual(old, req.Manifest) {
		result.State = "unchanged"
		return result, nil
	}
	result.State = "needs_sync"
	var disk syscall.Statfs_t
	if err := syscall.Statfs(filepath.Dir(req.Source), &disk); err != nil {
		return result, err
	}
	if uint64(req.Manifest.Bytes) > disk.Bavail*uint64(disk.Bsize) {
		return result, errors.New("insufficient free disk space for deployment staging")
	}
	if req.Action == "check" || req.DryRun {
		return result, nil
	}
	stage, err := os.MkdirTemp(filepath.Dir(req.Source), ".mutator-stage-")
	if err != nil {
		return result, err
	}
	stageName := filepath.Base(stage)
	defer parent.RemoveAll(stageName)
	tr := tar.NewReader(br)
	var total int64
	for _, f := range req.Manifest.Files {
		h, err := tr.Next()
		if err != nil {
			return result, err
		}
		if h.Typeflag != tar.TypeReg || h.Name != f.Path || h.Mode != int64(f.Mode) ||
			h.Size < 0 || h.Size > 64*domain.MiB {
			return result, errors.New("tar entry differs from deployment manifest")
		}
		total += h.Size
		if total > 256*domain.MiB {
			return result, errors.New("deployment exceeds 256 MiB")
		}
		b, err := io.ReadAll(io.LimitReader(tr, h.Size+1))
		if err != nil || int64(len(b)) != h.Size || mutationHash(b) != f.Hash {
			return result, fmt.Errorf("invalid or truncated deployment file %s", f.Path)
		}
		if err := mutationWrite(filepath.Join(stage, f.Path), b, f.Mode); err != nil {
			return result, err
		}
		// Preserve executable bits independently of the receiving user's umask.
		if err := os.Chmod(filepath.Join(stage, f.Path), f.Mode); err != nil {
			return result, err
		}
	}
	if total != req.Manifest.Bytes {
		return result, errors.New("deployment byte count differs from manifest")
	}
	if _, err := tr.Next(); err != io.EOF {
		return result, errors.New("unexpected trailing tar entry")
	}
	marker, err := json.Marshal(req.Manifest)
	if err != nil {
		return result, err
	}
	if err := mutationWrite(filepath.Join(stage, poolSyncMarker), marker, 0600); err != nil {
		return result, err
	}
	if exists {
		// Recheck after receipt, before replacing or deleting any existing data.
		if _, _, err := poolOwnedDeployment(parent, name, req.Dataset, req.Workspace); err != nil {
			return result, err
		}
		if err := parent.Rename(name, backup); err != nil {
			return result, err
		}
	}
	if err := parent.Rename(stageName, name); err != nil {
		if exists {
			_ = parent.Rename(backup, name)
		}
		return result, err
	}
	if exists {
		if err := parent.RemoveAll(backup); err != nil {
			return result, err
		}
	}
	result.State = "synced"
	return result, nil
}

func poolOwnedDeployment(parent *os.Root, name, dataset, workspace string) (PoolDeployment, bool, error) {
	var m PoolDeployment
	info, err := parent.Lstat(name)
	if os.IsNotExist(err) {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return m, false, errors.New("deployment source is not a private regular directory")
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return m, false, err
	}
	defer root.Close()
	f, err := root.Open(poolSyncMarker)
	if err != nil {
		return m, false, errors.New("refusing to modify an unmanaged source directory")
	}
	err = json.NewDecoder(io.LimitReader(f, 2<<20)).Decode(&m)
	f.Close()
	if err != nil || m.Version != 1 || m.Dataset != dataset || m.Workspace != workspace || len(m.Files) == 0 {
		return m, false, errors.New("deployment ownership does not match")
	}
	// Collect all non-metadata files, not just declared inputs: extra files,
	// changed hashes and symlinks must never be silently removed by clean.
	files, err := mutationCollect(domain.MutationPlan{Source: root.Name(), Include: []string{"."}})
	if err != nil || !reflect.DeepEqual(files, m.Files) {
		return m, false, errors.New("deployed source has changed or contains unowned files")
	}
	metadata, err := root.Lstat(".mutator")
	if err != nil || !metadata.IsDir() || metadata.Mode()&os.ModeSymlink != 0 {
		return m, false, errors.New("invalid deployment metadata directory")
	}
	entries, err := os.ReadDir(filepath.Join(root.Name(), ".mutator"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "deployment.json" || !entries[0].Type().IsRegular() {
		return m, false, errors.New("deployment metadata contains unowned files")
	}
	// mutationCollect intentionally skips these directories; they cannot be
	// hidden inside a managed deployment and then removed without inspection.
	dirs := map[string]bool{".": true}
	for _, file := range m.Files {
		for dir := filepath.Dir(file.Path); dir != "."; dir = filepath.Dir(dir) {
			dirs[dir] = true
		}
	}
	err = filepath.WalkDir(root.Name(), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root.Name(), path)
		if err != nil {
			return err
		}
		if rel == ".mutator" {
			return filepath.SkipDir
		}
		if rel != "." && mutationExcluded(filepath.ToSlash(rel), nil) {
			return errors.New("deployment contains unowned excluded paths")
		}
		if entry.IsDir() && !dirs[rel] {
			return errors.New("deployment contains an unowned directory")
		}
		return nil
	})
	return m, err == nil, err
}

// CheckPoolSourceWorkspace prevents a managed source from acquiring pending jobs
// in an untracked workspace, whose state could not be inspected during clean.
func CheckPoolSourceWorkspace(source, workspace string) error {
	info, err := os.Lstat(filepath.Join(source, ".mutator"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid managed source metadata")
	}
	f, err := os.Open(filepath.Join(source, poolSyncMarker))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var manifest PoolDeployment
	if err := json.NewDecoder(io.LimitReader(f, 2<<20)).Decode(&manifest); err != nil {
		return err
	}
	if manifest.Version != 1 || manifest.Workspace != workspace {
		return errors.New("managed source is bound to another workspace")
	}
	return nil
}
