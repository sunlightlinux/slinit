package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// The same "since" has the same monotonic value at every look, or every
// look at an idle terminal would announce a change. The clocks are read
// one after the other, some microseconds apart each time.
func TestIdleSinceMonotonicIsSteady(t *testing.T) {
	old := bothClocks
	t.Cleanup(func() { bothClocks = old; monoOffsetSet = false })
	const real0, mono0 = int64(2e15), int64(5e9)
	set, n := int64(0), int64(0)
	bothClocks = func() (int64, int64) {
		n++
		return real0 + n*1000 + set, mono0 + n*1000 + n*37%90
	}
	monoOffsetSet = false
	since := time.UnixMicro(real0 - 60e6)
	_, first := idleUSec(since)
	if d := int64(first) - (mono0 - 60e6); d < 0 || d > 90 {
		t.Errorf("monotonic %d, want about %d", first, mono0-60e6)
	}
	for i := 0; i < 50; i++ {
		if _, mono := idleUSec(since); mono != first {
			t.Fatalf("look %d: monotonic %d, was %d", i, mono, first)
		}
	}
	// The clock set an hour back is another distance.
	set = -3600e6
	_, after := idleUSec(since)
	if d := int64(after) - int64(first); d < 3599e6 {
		t.Errorf("after the clock was set: moved by %d us, want an hour", d)
	}
}

// When a session and a user came is recorded on both clocks, so a
// restarted daemon does not work the monotonic one out from a wall clock
// that was set since.
func TestTimestampMonotonicIsTheRecordedOne(t *testing.T) {
	rec := SessionRecord{ID: "c1", CreatedAt: "2001-01-01T00:00:00Z", CreatedMono: 1234567}
	if got := sessionPropValues(rec)["TimestampMonotonic"]; got != uint64(1234567) {
		t.Errorf("session TimestampMonotonic = %v, want 1234567", got)
	}
	if got := createdStamp(rec.CreatedAt, rec.CreatedMono).Monotonic; got != 1234567 {
		t.Errorf("Varlink Timestamp.monotonic = %v, want 1234567", got)
	}
}

// A second session of a user leaves the time the user came alone.
func TestSecondSessionKeepsTheUsersTimestamp(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	recordCtl(t)
	t.Cleanup(func() { m.userMgrs.inflight.Wait() })
	var ids []string
	session := func() {
		t.Helper()
		id, _, _, _, _, _, _, _, derr := m.CreateSession(root, 0, nsLeader(t),
			"login", "tty", "background", "", "", 0, "", "", false, "", "", nil)
		if derr != nil {
			t.Fatalf("CreateSession: %v", derr)
		}
		ids = append(ids, id)
	}
	t.Cleanup(func() {
		for _, id := range ids {
			_ = m.releaseSession(id)
		}
	})
	session()
	var rec SessionRecord
	var first, second UserRecord
	if !readJSON(sessionFile(ids[0]), &rec) || !readJSON(userFile(0), &first) {
		t.Fatal("no records")
	}
	if rec.CreatedMono == 0 || rec.CreatedMono > monotonicUSec() {
		t.Errorf("the session's monotonic time is %d", rec.CreatedMono)
	}
	if at := createdAtUS(rec.CreatedAt); at%uint64(time.Second/time.Microsecond) == 0 {
		t.Errorf("the session's time %s is in whole seconds", rec.CreatedAt)
	}
	session()
	if !readJSON(userFile(0), &second) {
		t.Fatal("no user record")
	}
	if !reflect.DeepEqual(first, second) {
		t.Errorf("the user's record changed with the second session:\n%+v\n%+v", first, second)
	}
}

// A user's runtime directory belongs to the user's primary group, with a
// later session as with the first one's mount.
func TestRuntimeDirGroup(t *testing.T) {
	passwd := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(passwd, []byte("ann:x:1000:100::/home/ann:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldPasswd, oldChown := passwdPath, chownRuntimeDir
	t.Cleanup(func() { passwdPath, chownRuntimeDir = oldPasswd, oldChown })
	passwdPath = passwd
	uid, gid := -1, -1
	chownRuntimeDir = func(_ string, u, g int) error { uid, gid = u, g; return nil }
	makeRuntimeDir(filepath.Join(t.TempDir(), "1000"), 1000, false, 1<<20, 256)
	if uid != 1000 || gid != 100 {
		t.Errorf("runtime directory given to %d:%d, want 1000:100", uid, gid)
	}
}
