package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"
)

// A record is read again once its file is another one, and what a caller
// does to its copy is its own.
func TestRecordCacheFollowsTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c1.json")
	five := uint64(5)
	want := SessionRecord{ID: "c1", UserID: 1, ExtraDeviceAccess: []string{"render"},
		Limits: &sessionLimits{CPUWeight: &five, RuntimeMaxUSec: &five}}
	read := func() (SessionRecord, bool) {
		var r SessionRecord
		ok := readJSON(path, &r)
		return r, ok
	}
	if _, ok := read(); ok {
		t.Error("read a file that is not there")
	}
	if err := writeJSONAtomic(path, want); err != nil {
		t.Fatal(err)
	}
	for range 3 { // parsed, then from the cache, each spoilt after use
		got, ok := read()
		if !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("read %+v, want %+v", got, want)
		}
		got.ExtraDeviceAccess[0] = "spoilt"
		*got.Limits.CPUWeight, *got.Limits.RuntimeMaxUSec = 7, 7
		got.Limits.TasksMax = 7
	}
	for uid := uint32(2); uid < 200; uid++ { // same size, within one tick
		want.UserID = 100 + uid%100
		if err := writeJSONAtomic(path, want); err != nil {
			t.Fatal(err)
		}
		if got, ok := read(); !ok || got.UserID != want.UserID {
			t.Fatalf("read uid %d after %d was written", got.UserID, want.UserID)
		}
	}
	// Written in place, as no daemon does: seen all the same.
	if err := os.WriteFile(path, []byte(`{"id":"c9"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := read(); got.ID != "c9" || got.UserID != 0 || got.Limits != nil {
		t.Errorf("read %+v from the new text", got)
	}
	if err := os.WriteFile(path, []byte(`{`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := read(); ok {
		t.Error("read a broken record")
	}
	_ = os.Remove(path)
	if _, ok := read(); ok {
		t.Error("read a record that was removed")
	}
	sessionRecords.mu.Lock()
	defer sessionRecords.mu.Unlock()
	if _, ok := sessionRecords.recs[path]; ok {
		t.Error("a removed record stays in memory")
	}
}

// A login or a switch writes the files whose text it changed, and no
// others: each write wakes every sd_login_monitor there is.
func TestCompatFilesAreWrittenWhenTheyChange(t *testing.T) {
	prevC, prevS := compatRoot, stateRoot
	compatRoot, stateRoot = t.TempDir(), t.TempDir()
	t.Cleanup(func() { compatRoot, stateRoot = prevC, prevS })
	inode := func(path string) uint64 {
		t.Helper()
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			t.Fatal(err)
		}
		return st.Ino
	}
	a := SessionRecord{ID: "c1", UserID: 1000, UserName: "a", Type: "tty", Class: "user", CreatedAt: "2026-12-17T00:00:00Z"}
	b := a
	b.ID, b.UserID, b.UserName = "c2", 1001, "b"
	m := &manager{}
	add := func(r SessionRecord) {
		t.Helper()
		if err := writeJSONAtomic(sessionFile(r.ID), r); err != nil {
			t.Fatal(err)
		}
		m.refreshActiveLocked()
	}
	add(a)
	first := inode(compatSessionFile("c1"))
	user := inode(compatUserFile(1000))
	add(b)
	if inode(compatSessionFile("c1")) != first || inode(compatUserFile(1000)) != user {
		t.Error("another user's login rewrote this one's files")
	}
	if _, err := os.Stat(compatSessionFile("c2")); err != nil {
		t.Error(err)
	}
	a.TTY = "tty9"
	add(a)
	if inode(compatSessionFile("c1")) == first {
		t.Error("a change was not written")
	}
	first = inode(compatSessionFile("c1"))
	a.TTY = "tty8" // as long as before
	add(a)
	if inode(compatSessionFile("c1")) == first {
		t.Error("a change of the same length was not written")
	}
	// Somebody's meddling is put right.
	if err := os.Chmod(compatSessionFile("c1"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.refreshActiveLocked()
	if fi, err := os.Stat(compatSessionFile("c1")); err != nil || fi.Mode() != 0o644 {
		t.Errorf("mode %v, %v", fi, err)
	}
	other := filepath.Join(t.TempDir(), "other")
	if err := os.Link(compatSessionFile("c1"), other); err != nil {
		t.Fatal(err)
	}
	m.refreshActiveLocked()
	if inode(compatSessionFile("c1")) == inode(other) {
		t.Error("a record with a second name was left as it was")
	}
}

// Only a file just as the daemon writes it is left alone.
func TestAsWritten(t *testing.T) {
	good := unix.Stat_t{Mode: unix.S_IFREG | 0o644, Size: 5, Nlink: 1, Uid: 10, Gid: 20}
	if !asWritten(&good, 5, 10, 20) {
		t.Error("the daemon's own file is written again")
	}
	for what, spoil := range map[string]func(*unix.Stat_t){
		"owner": func(st *unix.Stat_t) { st.Uid = 1000 },
		"group": func(st *unix.Stat_t) { st.Gid = 1000 },
		"link":  func(st *unix.Stat_t) { st.Nlink = 2 },
		"size":  func(st *unix.Stat_t) { st.Size = 4 },
		"mode":  func(st *unix.Stat_t) { st.Mode = unix.S_IFREG | 0o666 },
		"type":  func(st *unix.Stat_t) { st.Mode = unix.S_IFLNK | 0o644 },
	} {
		st := good
		spoil(&st)
		if asWritten(&st, 5, 10, 20) {
			t.Errorf("a file with another %s is left as it is", what)
		}
	}
}

// A record given to a user is taken back at the next login or switch.
func TestChownedCompatFileIsPutRight(t *testing.T) {
	if !inMountNSMapped(t) {
		return
	}
	path := filepath.Join(t.TempDir(), "c1")
	for _, owner := range [][2]int{{1, 0}, {0, 1}} {
		if err := writeCompatFile(path, []byte("x\n")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chown(path, owner[0], owner[1]); err != nil {
			t.Fatal(err)
		}
		if err := writeCompatFile(path, []byte("x\n")); err != nil {
			t.Fatal(err)
		}
		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil || st.Uid != 0 || st.Gid != 0 {
			t.Errorf("given to %v, it belongs to %d:%d, %v", owner, st.Uid, st.Gid, err)
		}
	}
}

// cached reports whether c holds a record for path.
func cached[T any](c *recordCache[T], path string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.recs[path]
	return ok
}

// A session that has ended leaves the cache, and its user with it.
func TestEndedSessionIsForgotten(t *testing.T) {
	m := usersBus(t) // with session c1 of uid 1000
	if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000, Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	loadSessionRecords()
	loadUserRecords()
	session, user := sessionFile("c1"), userFile(1000)
	if !cached(&sessionRecords, session) || !cached(&userRecords, user) {
		t.Fatal("the records are not in the cache: the test shows nothing")
	}
	if err := m.releaseSession("c1"); err != nil {
		t.Fatal(err)
	}
	if cached(&sessionRecords, session) {
		t.Error("the ended session's record is still in memory")
	}
	sessionMu.Lock()
	m.dropUserLocked(1000) // at once, whatever UserStopDelaySec says
	sessionMu.Unlock()
	if cached(&userRecords, user) {
		t.Error("the record of a user who has gone is still in memory")
	}
}

func TestRecordCacheIsBounded(t *testing.T) {
	c := recordCache[UserRecord]{max: 4, clone: func(u UserRecord) UserRecord { return u }}
	dir := t.TempDir()
	for uid := uint32(0); uid < 20; uid++ {
		path := filepath.Join(dir, strconv.Itoa(int(uid)))
		if err := writeJSONAtomic(path, UserRecord{UID: uid}); err != nil {
			t.Fatal(err)
		}
		var got UserRecord
		if !c.read(path, &got) || got.UID != uid {
			t.Fatalf("read %+v, want uid %d", got, uid)
		}
		if len(c.recs) > 4 {
			t.Fatalf("%d records in a cache of 4", len(c.recs))
		}
	}
	if sessionRecords.max <= 0 || userRecords.max <= 0 {
		t.Error("a cache with no room")
	}
}
