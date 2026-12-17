package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"golang.org/x/sys/unix"
)

// recordCache keeps the records under stateRoot as they were last parsed.
// The files stay the truth, and every read looks at the file: the parsed
// copy is used only while the file is the very same one. A login looks at
// every session several times over, and parsing them anew each time made
// the thousandth login of a machine far dearer than the first.
type recordCache[T any] struct {
	mu   sync.Mutex
	recs map[string]cachedRecord[T]
	// clone makes a copy that shares nothing a caller may write to.
	clone func(T) T
	// max bounds it, should records go without forget: over it, all are
	// read again.
	max int
}

type cachedRecord[T any] struct {
	id  fileID
	rec T
}

// fileID tells one file from the next of its name. Records are replaced by
// rename (writeJSONAtomic), so a new one has an inode of its own, and on
// tmpfs, where stateRoot is, inode numbers are not used again.
type fileID struct {
	dev, ino     uint64
	size         int64
	mtime, ctime unix.Timespec
}

func fileIDOf(st *unix.Stat_t) fileID {
	return fileID{uint64(st.Dev), st.Ino, st.Size, st.Mtim, st.Ctim}
}

var (
	sessionRecords = recordCache[SessionRecord]{max: 16384, clone: cloneSessionRecord}
	userRecords    = recordCache[UserRecord]{max: 16384, clone: func(u UserRecord) UserRecord { return u }}
)

func cloneSessionRecord(r SessionRecord) SessionRecord {
	r.ExtraDeviceAccess = slices.Clone(r.ExtraDeviceAccess)
	if r.Limits != nil {
		l := *r.Limits
		l.CPUWeight, l.RuntimeMaxUSec = clonePtr(l.CPUWeight), clonePtr(l.RuntimeMaxUSec)
		r.Limits = &l
	}
	return r
}

func clonePtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// read is readJSON for a record.
func (c *recordCache[T]) read(path string, out *T) bool {
	var st unix.Stat_t
	if unix.Stat(path, &st) != nil {
		c.forget(path)
		return false
	}
	c.mu.Lock()
	e, ok := c.recs[path]
	c.mu.Unlock()
	if ok && e.id == fileIDOf(&st) {
		*out = c.clone(e.rec)
		return true
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	// The file that is read, which may be a newer one than the one above.
	if unix.Fstat(int(f.Fd()), &st) != nil {
		return false
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return false
	}
	var rec T
	if json.Unmarshal(b, &rec) != nil {
		return false
	}
	c.mu.Lock()
	if c.recs == nil || len(c.recs) >= c.max {
		c.recs = map[string]cachedRecord[T]{}
	}
	c.recs[path] = cachedRecord[T]{fileIDOf(&st), c.clone(rec)}
	c.mu.Unlock()
	*out = rec
	return true
}

// forget drops a record whose file has gone.
func (c *recordCache[T]) forget(path string) {
	c.mu.Lock()
	delete(c.recs, path)
	c.mu.Unlock()
}

// writeCompatFile is writeFileAtomic for the files under compatRoot,
// leaving one alone that says the same already. Every login and VT switch
// goes over all of them, and each one written wakes every process with an
// sd_login_monitor, as polkitd and most desktops have.
func writeCompatFile(path string, data []byte) error {
	if saysAlready(path, data) {
		return nil
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	return writeFileAtomic(path, data, 0644)
}

func saysAlready(path string, data []byte) bool {
	var st unix.Stat_t
	if unix.Lstat(path, &st) != nil || !asWritten(&st, len(data), os.Geteuid(), os.Getegid()) {
		return false
	}
	b, err := os.ReadFile(path)
	return err == nil && string(b) == string(data)
}

// asWritten reports whether st is what writeFileAtomic leaves behind for
// size bytes written by uid and gid: a file of theirs, 0644, with no other
// name. Whoever owns it could change it, so one given away is replaced.
func asWritten(st *unix.Stat_t, size, uid, gid int) bool {
	return st.Mode == unix.S_IFREG|0644 && st.Size == int64(size) && st.Nlink == 1 &&
		st.Uid == uint32(uid) && st.Gid == uint32(gid)
}
