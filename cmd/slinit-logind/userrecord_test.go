package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func u64(v uint64) *uint64 { return &v }

func TestParseUserRecordLogindFields(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	rec := []byte(`{"userName":"alice","uid":1000,"stopDelayUSec":5000000,"killProcesses":true,
		"perMachine":[{"matchHostname":["box"],"killProcesses":false},
		              {"matchMachineId":"FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF","stopDelayUSec":1},
		              {"matchNotMachineId":"ffffffffffffffffffffffffffffffff","stopDelayUSec":7000000}]}`)
	s, ok := parseUserRecord(rec, "alice", 1000, id, "box")
	if !ok || s.KillProcesses == nil || *s.KillProcesses || s.StopDelayUSec == nil || *s.StopDelayUSec != 7000000 {
		t.Fatalf("got %+v ok=%v; want killProcesses false (box) and stopDelayUSec 7s (not that machine)", s, ok)
	}
	if _, ok := parseUserRecord(rec, "bob", 1000, id, "box"); ok {
		t.Error("alice's record was taken for bob")
	}
	if _, ok := parseUserRecord(rec, "alice", 1001, id, "box"); ok {
		t.Error("a record with uid 1000 was taken for uid 1001")
	}
	if _, ok := parseUserRecord([]byte(`{"userName":"alice",}`), "alice", 1000, id, "box"); ok {
		t.Error("broken JSON was taken")
	}
}

func TestUserRecordDecisions(t *testing.T) {
	no, yes := false, true
	for _, c := range []struct {
		s          userRecordSettings
		configured bool
		want       bool
	}{
		{userRecordSettings{}, true, true},
		{userRecordSettings{}, false, false},
		{userRecordSettings{KillProcesses: &no}, true, false},
		{userRecordSettings{KillProcesses: &yes}, false, true},
	} {
		if got := c.s.kill(c.configured); got != c.want {
			t.Errorf("kill(%v) with %+v = %v, want %v", c.configured, c.s, got, c.want)
		}
	}
	if d := (userRecordSettings{}).stopDelay(10 * time.Second); d != 10*time.Second {
		t.Errorf("no record: %v", d)
	}
	if d := (userRecordSettings{StopDelayUSec: u64(0)}).stopDelay(10 * time.Second); d != 0 {
		t.Errorf("stopDelayUSec 0: %v", d)
	}
	if d := (userRecordSettings{StopDelayUSec: u64(^uint64(0))}).stopDelay(10 * time.Second); d >= 0 {
		t.Errorf("stopDelayUSec infinity: %v, want negative (never)", d)
	}
}

// The file is found as systemd finds it (the first directory that has
// it) and used only when nobody else may write it.
func TestLoadUserRecord(t *testing.T) {
	root := t.TempDir()
	orig, origID, origHost := userdbDirs, machineIDPath, hostnameFn
	t.Cleanup(func() { userdbDirs, machineIDPath, hostnameFn = orig, origID, origHost })
	userdbDirs = []string{filepath.Join(root, "etc"), filepath.Join(root, "lib")}
	machineIDPath = filepath.Join(root, "machine-id")
	hostnameFn = func() (string, error) { return "box", nil }
	for _, d := range userdbDirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(dir, body string, mode os.FileMode) string {
		p := filepath.Join(dir, "alice.user")
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	if s := loadUserRecord("alice", 1000); s.StopDelayUSec != nil || s.KillProcesses != nil {
		t.Errorf("no record: %+v", s)
	}
	write(userdbDirs[1], `{"userName":"alice","stopDelayUSec":1}`, 0o644)
	if s := loadUserRecord("alice", 1000); s.StopDelayUSec == nil || *s.StopDelayUSec != 1 {
		t.Errorf("the record in the second directory was not found: %+v", s)
	}
	p := write(userdbDirs[0], `{"userName":"alice","stopDelayUSec":2}`, 0o644)
	if s := loadUserRecord("alice", 1000); s.StopDelayUSec == nil || *s.StopDelayUSec != 2 {
		t.Errorf("the first directory does not win: %+v", s)
	}
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	if s := loadUserRecord("alice", 1000); s.StopDelayUSec != nil {
		t.Errorf("a record others may write was used: %+v", s)
	}
	if s := loadUserRecord("../alice", 1000); s.StopDelayUSec != nil {
		t.Errorf("a name with a slash reached a file: %+v", s)
	}
}

// Through the real path: UserStopDelaySec says an hour, the user's record
// says 50 ms, and the manager stops at once (the record wins, as in
// systemd's user_get_stop_delay).
func TestUserManagerStopDelayFromTheRecord(t *testing.T) {
	m := userMgrWorld(t, time.Hour)
	c := recordCtl(t)
	dir := t.TempDir()
	orig := userdbDirs
	userdbDirs = []string{dir}
	t.Cleanup(func() { userdbDirs = orig })
	if err := os.WriteFile(filepath.Join(dir, "alice.user"),
		[]byte(`{"userName":"alice","uid":1000,"stopDelayUSec":50000}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// A stop still pending at the end (the record ignored: an hour) is
	// called off, as a new login calls it off, so a failure fails rather
	// than waits out the hour in userMgrWorld's cleanup.
	t.Cleanup(func() {
		m.userMgrs.mu.Lock()
		defer m.userMgrs.mu.Unlock()
		for uid, tm := range m.userMgrs.stops {
			if tm.Stop() {
				m.userMgrs.inflight.Done()
			}
			delete(m.userMgrs.stops, uid)
		}
	})
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, UserName: "alice"})
	m.startUserManager(1000, "alice")
	if got := c.wait(1); len(got) != 1 {
		t.Fatalf("calls %q", got)
	}
	_ = os.Remove(sessionFile("c1"))
	sessionMu.Lock()
	m.userManagerLastSessionGone(1000, "alice")
	sessionMu.Unlock()
	if got := c.wait(2); len(got) != 2 || got[1] != "stop user-manager@1000" {
		t.Errorf("the record's 50 ms stop delay was not used over the hour configured: %q", got)
	}
}

// A FIFO where a record goes is refused at once, not waited on.
func TestLoadUserRecordFIFODoesNotBlock(t *testing.T) {
	dir := t.TempDir()
	orig := userdbDirs
	userdbDirs = []string{dir}
	t.Cleanup(func() { userdbDirs = orig })
	if err := unix.Mkfifo(filepath.Join(dir, "alice.user"), 0o644); err != nil {
		t.Skip(err)
	}
	done := make(chan userRecordSettings, 1)
	go func() { done <- loadUserRecord("alice", 1000) }()
	select {
	case s := <-done:
		if s.StopDelayUSec != nil || s.KillProcesses != nil {
			t.Errorf("settings from a FIFO: %+v", s)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("loadUserRecord blocked on a FIFO")
	}
}
