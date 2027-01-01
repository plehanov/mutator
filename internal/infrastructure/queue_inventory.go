//go:build linux

package infrastructure

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type queueFileStamp struct {
	device, inode uint64
	size          int64
	modified      syscall.Timespec
	changed       syscall.Timespec
}

// queueInventory is scoped to one runner and one in-memory state. Restart
// always revalidates the spool against the recovered state.
type queueInventory struct {
	state    *State
	accepted map[string]queueFileStamp
}

func queueStamp(path string) (queueFileStamp, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(path, &st); err != nil {
		return queueFileStamp{}, &os.PathError{Op: "lstat", Path: path, Err: err}
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return queueFileStamp{}, fmt.Errorf("queue entry is not a regular file: %s", path)
	}
	return queueFileStamp{device: st.Dev, inode: st.Ino, size: st.Size, modified: st.Mtim, changed: st.Ctim}, nil
}

func (q *queueInventory) ingest(s *State) error {
	if q.state != s {
		q.state, q.accepted = s, nil
	}
	next := make(map[string]queueFileStamp, len(q.accepted))
	if err := q.scan(s, "jobs", ingestJob, next); err != nil {
		return err
	}
	if err := q.scan(s, "batches", ingestBatch, next); err != nil {
		return err
	}
	q.accepted = next
	return nil
}

func (q *queueInventory) scan(s *State, dir string, accept func(*State, string) error, next map[string]queueFileStamp) error {
	root := filepath.Join(s.Config.StateDir, dir)
	files, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".json") {
			continue
		}
		path := filepath.Join(root, file.Name())
		before, err := queueStamp(path)
		if err != nil {
			return err
		}
		if previous, ok := q.accepted[path]; !ok || previous != before {
			if err := accept(s, path); err != nil {
				return err
			}
			after, err := queueStamp(path)
			if err != nil {
				return err
			}
			if before != after {
				return fmt.Errorf("queue entry changed during admission: %s", path)
			}
		}
		next[path] = before
	}
	return nil
}
