// Package statefile reads and replaces the small files slinit keeps
// across a boot: the saved clock, the last runs of persistent timers.
// PID 1 reads them early, when nothing can help it, so a read must not
// wait and must not take in a file of any size; and a write must leave
// the old content or the new one after a power cut.
package statefile

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// inFlight counts the reads and writes under way. The thread of one on a
// disk that does not answer waits in the kernel, where nothing ends it, and
// an execve waits for every thread of the process: PID 1 asks Settle first.
var inFlight struct {
	mu   sync.Mutex
	n    int
	idle chan struct{} // closed when n is 0 again; nil while nobody waits
}

// Begin counts work on a state file until the function it returns is
// called. Read, Commit and SyncDir count themselves; a caller does it for
// what it does around them.
func Begin() (end func()) {
	inFlight.mu.Lock()
	inFlight.n++
	inFlight.mu.Unlock()
	return func() {
		inFlight.mu.Lock()
		defer inFlight.mu.Unlock()
		inFlight.n--
		if inFlight.n == 0 && inFlight.idle != nil {
			close(inFlight.idle)
			inFlight.idle = nil
		}
	}
}

// Settle waits, at most limit, until no work on a state file is under way,
// and reports whether that is so.
func Settle(limit time.Duration) bool {
	inFlight.mu.Lock()
	if inFlight.n == 0 {
		inFlight.mu.Unlock()
		return true
	}
	if inFlight.idle == nil {
		inFlight.idle = make(chan struct{})
	}
	idle := inFlight.idle
	inFlight.mu.Unlock()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-idle:
		return true
	case <-timer.C:
		return false
	}
}

// Read returns the content of the regular file at path, which may be a
// link to one. Anything else is an error: opening a FIFO with os.ReadFile
// waits for a writer, for good. So is a file of more than max bytes.
func Read(path string, max int64) ([]byte, error) {
	defer Begin()()
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s: larger than %d bytes", path, max)
	}
	return data, nil
}

// Commit puts tmp, a file written beside path, in path's place, and closes
// it. The data is on the disk before the name is: without that, a power
// cut soon after the rename leaves an empty file on a file system that
// writes the name first (XFS, F2FS, and ext4 when path is new), and the
// old content is gone as well. On an error tmp is removed and path is
// what it was.
//
// A file system that has no fsync for a regular file (EINVAL, ENOTSUP) gets
// the rename without it: the record is worth having all the same.
func Commit(tmp *os.File, path string) error {
	defer Begin()()
	err := fsync(tmp)
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) {
		if note := unsyncedNote.Load(); note != nil {
			(*note)(path, err)
		}
		err = nil
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return err
	}
	SyncDir(filepath.Dir(path))
	return nil
}

// SyncDir makes a rename, a new name or a removal in dir survive a power
// cut. Best effort: the change is made either way, and some file systems
// refuse fsync on a directory.
func SyncDir(dir string) {
	defer Begin()()
	if d, err := os.Open(dir); err == nil {
		_ = fsync(d)
		d.Close()
	}
}

var unsyncedNote atomic.Pointer[func(path string, err error)]

// SetUnsyncedNote has Commit call fn for a file it could put in place but
// not sync, because its file system has no fsync.
func SetUnsyncedNote(fn func(path string, err error)) { unsyncedNote.Store(&fn) }

var syncHook atomic.Pointer[func(*os.File) error]

// SetSyncHook has Commit and SyncDir call fn in place of fsync until the function it
// returns is called. For tests.
func SetSyncHook(fn func(*os.File) error) (restore func()) {
	old := syncHook.Swap(&fn)
	return func() { syncHook.Store(old) }
}

func fsync(f *os.File) error {
	if fn := syncHook.Load(); fn != nil {
		return (*fn)(f)
	}
	return f.Sync()
}
