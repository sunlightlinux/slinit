package main

import (
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// withLiveSessions points stateRoot at a fresh directory holding records
// for sessions c1..cN, with the counter where allocating them left it.
func withLiveSessions(t *testing.T, n int) {
	t.Helper()
	sessionRoots(t)
	for i := 0; i < n; i++ {
		id, err := nextSessionID()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeJSONAtomic(sessionFile(id), SessionRecord{ID: id, UserID: 1000, LeaderPID: 4242}); err != nil {
			t.Fatal(err)
		}
	}
}

// The counter was rewritten in place: open with O_TRUNC, then write. A
// write that failed — /run full — left it empty, the empty file read back
// as 0, and the next login was handed c1 again, whose record CreateSession
// then overwrote although that session was still running.
func TestSessionIDCounterSurvivesAFailedWrite(t *testing.T) {
	if inFreshProcess(t) {
		return
	}
	withLiveSessions(t, 3)

	// /run out of space, modelled by RLIMIT_FSIZE=0: the open succeeds
	// and the write fails with EFBIG.
	signal.Ignore(syscall.SIGXFSZ)
	defer signal.Reset(syscall.SIGXFSZ)
	var old unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &old); err != nil {
		t.Fatal(err)
	}
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: 0, Max: old.Max}); err != nil {
		t.Skipf("cannot lower RLIMIT_FSIZE: %v", err)
	}
	_, err := nextSessionID()
	if rerr := unix.Setrlimit(unix.RLIMIT_FSIZE, &old); rerr != nil {
		t.Fatal(rerr)
	}
	if err == nil {
		t.Fatal("allocation succeeded with no space to record it")
	}

	id, err := nextSessionID()
	if err != nil {
		t.Fatal(err)
	}
	if id != "c4" {
		t.Errorf("next id after the failed write is %s, want c4 (c1-c3 are live)", id)
	}
}

// Whatever the counter says, an id a live session holds is never handed
// out again.
func TestSessionIDSkipsLiveSessions(t *testing.T) {
	withLiveSessions(t, 3)
	if err := os.WriteFile(filepath.Join(stateRoot, "next-session-id"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	id, err := nextSessionID()
	if err != nil {
		t.Fatal(err)
	}
	if sessionExistsLocked(id) {
		t.Errorf("allocated %s, which a live session holds", id)
	}
}

// A counter that cannot be read keeps nobody from logging in: ids go on
// after those in use, and it is replaced.
func TestSessionIDUnreadableCounterIsReplaced(t *testing.T) {
	sessionRoots(t)
	orig := readSessionCounter
	t.Cleanup(func() { readSessionCounter = orig })
	readSessionCounter = func(path string) ([]byte, error) {
		return nil, &os.PathError{Op: "read", Path: path, Err: syscall.EIO}
	}
	counter := filepath.Join(stateRoot, "next-session-id")
	if err := os.WriteFile(counter, []byte("1"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRecord(t, "c4", "")
	makeScope(t, sessionCgroupRoot, "c9", true)
	for _, want := range []string{"c10", "c11"} {
		id, err := nextSessionID()
		if err != nil || id != want {
			t.Fatalf("next id %q, %v, want %s (c4 and c9 are in use)", id, err, want)
		}
		writeRecord(t, id, "")
	}
	if b, err := os.ReadFile(counter); err != nil || string(b) != "11" {
		t.Errorf("the counter is %q, %v, want 11", b, err)
	}
}

// After the last number there is comes the first that is free, not c0.
func TestSessionIDPastTheLastNumber(t *testing.T) {
	sessionRoots(t)
	if err := os.WriteFile(filepath.Join(stateRoot, "next-session-id"), []byte("18446744073709551614"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeRecord(t, "c18446744073709551615", "")
	writeRecord(t, "c1", "")
	if id, err := nextSessionID(); err != nil || id != "c2" {
		t.Errorf("next id %q, %v, want c2", id, err)
	}
}

// A start without the counter still removes the scopes that are left.
func TestSweepOrphanScopesWithoutTheCounter(t *testing.T) {
	sessionRoots(t)
	left := makeScope(t, sessionCgroupRoot, "c3", false)
	live := makeScope(t, sessionCgroupRoot, "c4", false)
	writeRecord(t, "c4", live)
	m := &manager{scopes: testReaper(t, &fakeCgroup{})}
	m.sweepOrphanScopes()
	if fileExists(left) {
		t.Error("the empty scope c3 is still there")
	}
	if !fileExists(live) {
		t.Error("the scope of session c4 is gone")
	}
}

// With the counter lost or of no use, ids go on after every one that
// something still goes by, whether that is a session, a scope or the note
// that a scope is being stopped; and a counter that is behind skips them.
func TestSessionIDNotReusedWithoutTheCounter(t *testing.T) {
	inUse := map[string]func(t *testing.T, id string){
		"session": func(t *testing.T, id string) { writeRecord(t, id, "") },
		"scope":   func(t *testing.T, id string) { makeScope(t, sessionCgroupRoot, id, true) },
		"note": func(t *testing.T, id string) {
			if err := os.MkdirAll(filepath.Dir(stoppingNote(id)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(stoppingNote(id), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		},
	}
	none := "none"
	for what, use := range inUse {
		for _, c := range []struct{ counter, first string }{
			{none, "c13"}, {"", "c13"}, {"garbage", "c13"}, {"-1", "c13"},
			{"18446744073709551615", "c13"}, {"99999999999999999999999", "c13"},
			{"2", "c4"}, {"11", "c13"}, {"20\n", "c21"},
		} {
			t.Run(what+"/"+c.counter, func(t *testing.T) {
				sessionRoots(t)
				use(t, "c3")
				use(t, "c12")
				if c.counter != none {
					if err := os.WriteFile(filepath.Join(stateRoot, "next-session-id"), []byte(c.counter), 0o644); err != nil {
						t.Fatal(err)
					}
				}
				id, err := nextSessionID()
				if err != nil || id != c.first {
					t.Errorf("next id %q, %v, want %s (c3 and c12 are in use)", id, err, c.first)
				}
			})
		}
	}
}

// The first session of a boot is c1, whatever other cgroups there are.
func TestSessionIDFirstOfABoot(t *testing.T) {
	sessionRoots(t)
	for _, name := range []string{"system.slice", "c", "c0", "c07", "cx", "containers", "c18446744073709551615"} {
		makeScope(t, sessionCgroupRoot, name, false)
	}
	if id, err := nextSessionID(); err != nil || id != "c1" {
		t.Errorf("next id %q, %v, want c1", id, err)
	}
}

// A session's and user's Timestamp is when it was created, in µs, not 0.
func TestCreatedAtTimestamp(t *testing.T) {
	if got := createdAtUS("2026-11-28T20:52:45Z"); got != 1795899165000000 {
		t.Errorf("createdAtUS = %d", got)
	}
	for _, bad := range []string{"", "yesterday", "1970-01-01T00:00:00Z"} {
		if got := createdAtUS(bad); got != 0 {
			t.Errorf("createdAtUS(%q) = %d, want 0", bad, got)
		}
	}
	v := sessionPropValues(SessionRecord{ID: "c1", CreatedAt: "2026-11-28T20:52:45Z"})
	if v["Timestamp"] != uint64(1795899165000000) {
		t.Errorf("session Timestamp = %v", v["Timestamp"])
	}
}
