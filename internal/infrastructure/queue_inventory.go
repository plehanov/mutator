//go:build linux

package infrastructure

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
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
	content       [sha256.Size]byte
}

// queueInventory is scoped to one runner and one in-memory state. Restart
// always revalidates the spool against the recovered state.
type queueInventory struct {
	state    *State
	accepted map[string]queueFileStamp
	buffer   [32 * 1024]byte
}

func queueStamp(path string, buffer []byte) (queueFileStamp, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return queueFileStamp{}, &os.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	defer file.Close()
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return queueFileStamp{}, &os.PathError{Op: "fstat", Path: path, Err: err}
	}
	if st.Mode&syscall.S_IFMT != syscall.S_IFREG {
		return queueFileStamp{}, fmt.Errorf("queue entry is not a regular file: %s", path)
	}
	// Linux file timestamps can stay unchanged on consecutive writes in one tick.
	// Hash the bytes so a same-size in-place rewrite cannot bypass admission.
	h := sha256.New()
	const maxQueueFile = 64 * 1024 * 1024
	n, err := io.CopyBuffer(h, io.LimitReader(file, maxQueueFile+1), buffer)
	if err != nil {
		return queueFileStamp{}, err
	}
	if n > maxQueueFile {
		return queueFileStamp{}, fmt.Errorf("queue entry exceeds 64 MiB: %s", path)
	}
	if n != st.Size {
		return queueFileStamp{}, fmt.Errorf("queue entry changed while reading: %s", path)
	}
	var stamp queueFileStamp
	stamp.device, stamp.inode, stamp.size = st.Dev, st.Ino, st.Size
	stamp.modified, stamp.changed = st.Mtim, st.Ctim
	h.Sum(stamp.content[:0])
	return stamp, nil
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
		before, err := queueStamp(path, q.buffer[:])
		if err != nil {
			return err
		}
		if previous, ok := q.accepted[path]; !ok || previous != before {
			if err := accept(s, path); err != nil {
				return err
			}
			after, err := queueStamp(path, q.buffer[:])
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
