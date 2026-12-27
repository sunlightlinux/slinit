package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// What a slinit-logind restarted within the boot makes of the sessions
// and scopes the last one left in /run and /sys/fs/cgroup:
// adoptSessions, as main calls it.

// restartRoots gives the test its own session records, cgroup root and
// scope reaper, as sessionRoots does, with a session counter at 9.
func restartRoots(t *testing.T) *manager {
	t.Helper()
	sessionRoots(t)
	if err := os.WriteFile(filepath.Join(stateRoot, "next-session-id"), []byte("9\n"), 0644); err != nil {
		t.Fatal(err)
	}
	orig := compatRoot
	compatRoot = t.TempDir()
	m := &manager{}
	m.scopes = testReaper(t, &fakeCgroup{})
	t.Cleanup(func() {
		defer func() { compatRoot = orig }()
		for _, id := range []string{"c1", "c2", "c3", "c4"} {
			m.stopLeaderWatch(id)
		}
		// Let a release in flight finish before the roots go away.
		sessionMu.Lock()
		sessionMu.Unlock() //lint:ignore SA2001 a barrier, not a critical section
	})
	return m
}

func writeLeaderRecord(t *testing.T, id string, leader uint32, pidfd uint64) {
	t.Helper()
	rec := SessionRecord{ID: id, UserID: 4242, LeaderPID: leader, LeaderPIDFDID: pidfd,
		Scope: filepath.Join(sessionCgroupRoot, id)}
	if err := writeJSONAtomic(sessionFile(id), rec); err != nil {
		t.Fatal(err)
	}
}

// deadLeader is the pid of a process that has exited and been reaped.
func deadLeader(t *testing.T) uint32 {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot spawn helper: %v", err)
	}
	return uint32(cmd.Process.Pid)
}

// A session whose leader died while no slinit-logind ran is ended at
// the start, and its scope, which a process of the session still
// holds, is removed once that process goes (elogind's "live orphaned"
// session: here the session ends, the scope is reaped as any other).
// One whose leader lives is kept and watched; a scope no record names
// goes.
func TestRestartLeaderGoneAliveAndLeftoverScope(t *testing.T) {
	alive := liveLeader(t) // before the roots: killed after its watch has stopped
	m := restartRoots(t)
	writeLeaderRecord(t, "c1", deadLeader(t), 0)
	orphan := makeScope(t, sessionCgroupRoot, "c1", true)
	writeLeaderRecord(t, "c2", alive, pidfdID(alive))
	live := makeScope(t, sessionCgroupRoot, "c2", true)
	leftover := makeScope(t, sessionCgroupRoot, "c7", false)

	m.adoptSessions()

	if fileExists(sessionFile("c1")) {
		t.Error("session c1 kept although its leader is gone")
	}
	if !fileExists(sessionFile("c2")) {
		t.Error("session c2 ended although its leader lives")
	}
	if _, err := os.Stat(leftover); !os.IsNotExist(err) {
		t.Errorf("leftover scope c7 not removed: %v", err)
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("live session's scope removed: %v", err)
	}
	if n := m.scopes.pending(); n != 1 {
		t.Fatalf("pending = %d, want c1's populated scope watched", n)
	}
	setPopulated(t, orphan, false)
	waitGone(t, orphan)
	m.leaderMu.Lock()
	watched := m.leaderWatches["c2"] != nil
	m.leaderMu.Unlock()
	if !watched {
		t.Error("the live leader of c2 is not watched")
	}
}

// The record names its leader by pidfd inode as well as by number. A
// leader that died while no slinit-logind ran frees its number, and a
// process started since may hold it: that is not the session's leader,
// and the session has to end as it would have had the number stayed
// free, not live on watching a stranger.
func TestRestartLeaderPIDReused(t *testing.T) {
	stranger := liveLeader(t) // before the roots: killed after its watch has stopped
	m := restartRoots(t)
	ino := pidfdID(stranger)
	if ino == 0 {
		t.Skip("no pidfs: a pidfd names no process")
	}
	writeLeaderRecord(t, "c3", stranger, ino+1) // the leader that had the number
	scope := makeScope(t, sessionCgroupRoot, "c3", false)
	writeLeaderRecord(t, "c4", stranger, ino) // the stranger is this one's leader

	m.adoptSessions()

	if fileExists(sessionFile("c3")) {
		t.Error("session c3 kept: its leader's number is another process's now")
	}
	waitGone(t, scope)
	if !fileExists(sessionFile("c4")) {
		t.Error("session c4 ended although its leader lives")
	}
}

// stubbornSession is a session of root's with no leader, whose one
// process ignores SIGTERM and SIGHUP. done is closed when it ends.
func stubbornSession(t *testing.T, id string) (cmd *exec.Cmd, done chan struct{}) {
	t.Helper()
	cmd = exec.Command("sh", "-c", `trap "" TERM HUP; exec sleep 60`)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done = make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	comm := fmt.Sprintf("/proc/%d/comm", cmd.Process.Pid)
	waitUntil(t, 10*time.Second, "the helper to exec sleep", func() bool {
		b, _ := os.ReadFile(comm)
		return string(b) == "sleep\n"
	})
	scope := sessionScopePath(id)
	if err := os.MkdirAll(scope, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(scope, "cgroup.procs"), fmt.Appendln(nil, cmd.Process.Pid), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(sessionFile(id), SessionRecord{ID: id, UserID: 0, Scope: scope}); err != nil {
		t.Fatal(err)
	}
	return cmd, done
}

// wasKilled waits for the process of a stubbornSession to be SIGKILLed.
func wasKilled(t *testing.T, cmd *exec.Cmd, done chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the terminated session's process outlived the restart")
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGKILL {
		t.Errorf("it ended with %v, want SIGKILL", cmd.ProcessState)
	}
}

// A daemon that ends between the SIGTERM of TerminateSession and the
// SIGKILL leaves the rest to the next one. What a session that ended by
// itself left running is not stopped.
func TestRestartFinishesStoppingAScope(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	nsLogind(t)
	orig := terminateGrace
	t.Cleanup(func() { terminateGrace = orig })
	if err := os.WriteFile(filepath.Join(stateRoot, "next-session-id"), []byte("2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c1, c1done := stubbornSession(t, "c1")
	_, c2done := stubbornSession(t, "c2")

	// The first daemon does not live to see the end of the grace period.
	terminateGrace = time.Hour
	m := &manager{scopes: testReaper(t, &fakeCgroup{})}
	if err := m.terminateSession("c1"); err != nil {
		t.Fatal(err)
	}
	if err := m.releaseSession("c2"); err != nil {
		t.Fatal(err)
	}

	// Nor does the second, so which scopes a restart stops can be read off
	// the notes, with no kill of c2 still to come.
	next := &manager{scopes: testReaper(t, &fakeCgroup{})}
	next.adoptSessions()
	if !fileExists(stoppingNote(sessionScopePath("c1"))) {
		t.Error("the restart forgot that c1 was being stopped")
	}
	if fileExists(stoppingNote(sessionScopePath("c2"))) {
		t.Error("the restart stops what c2 left running")
	}

	terminateGrace = 50 * time.Millisecond
	next = &manager{scopes: testReaper(t, &fakeCgroup{})}
	next.adoptSessions()
	wasKilled(t, c1, c1done)
	waitUntil(t, 10*time.Second, "the note to go", func() bool { return !fileExists(stoppingNote(sessionScopePath("c1"))) })
	select {
	case <-c2done:
		t.Error("what a session left running was stopped by the restart")
	default:
	}
}

// A daemon that ended before it had removed the terminated session's
// record. The leader may take its time, or never go.
func TestRestartFinishesTerminatingASession(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	nsLogind(t)
	orig := terminateGrace
	t.Cleanup(func() { terminateGrace = orig })
	c1, done := stubbornSession(t, "c1")
	rec := SessionRecord{ID: "c1", Scope: sessionScopePath("c1"),
		LeaderPID: uint32(c1.Process.Pid), LeaderPIDFDID: pidfdID(uint32(c1.Process.Pid))}
	if err := writeJSONAtomic(sessionFile("c1"), rec); err != nil {
		t.Fatal(err)
	}
	terminateGrace = time.Hour
	(&manager{scopes: testReaper(t, &fakeCgroup{})}).stopScope(rec) // and no further

	terminateGrace = 50 * time.Millisecond
	next := &manager{scopes: testReaper(t, &fakeCgroup{})}
	next.adoptSessions()
	if fileExists(sessionFile("c1")) {
		t.Error("the session that was being terminated is back")
	}
	wasKilled(t, c1, done)
}

// A session the restart ends is stopped by that once. Were the scopes with
// no session looked at after it, this one would be such a scope by then, with
// its note, and be sent the signals again.
func TestRestartStopsAScopeOnce(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	nsLogind(t)
	orig, origProcs := terminateGrace, scopeProcs
	t.Cleanup(func() { terminateGrace, scopeProcs = orig, origProcs })
	terminateGrace = time.Hour
	if err := os.WriteFile(filepath.Join(stateRoot, "next-session-id"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stubbornSession(t, "c1")
	(&manager{scopes: testReaper(t, &fakeCgroup{})}).stopScope(SessionRecord{ID: "c1", Scope: sessionScopePath("c1")}) // and no further

	listed := 0
	scopeProcs = func(scope string) []int {
		if scope == sessionScopePath("c1") {
			listed++
		}
		return origProcs(scope)
	}
	(&manager{scopes: testReaper(t, &fakeCgroup{})}).adoptSessions()
	if fileExists(sessionFile("c1")) {
		t.Error("the session that was being terminated is back")
	}
	// A stop lists a scope with a process in it three times (signalProcs).
	if listed != 3 {
		t.Errorf("the scope's processes were listed %d times, want 3, for one stop", listed)
	}
}

// The note that a scope is being stopped does not outlive the scope, nor
// reach another session of that name.
func TestStoppingNoteGoesWithItsScope(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := sessionsWorld(t)
	m.scopes = testReaper(t, &fakeCgroup{})
	note := func(id string) string { return stoppingNote(sessionScopePath(id)) }
	if err := os.MkdirAll(filepath.Dir(note("c1")), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"c1", "c7"} {
		if err := os.WriteFile(note(id), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	id, derr := m.loginForTest(nsLeader(t))
	if derr != nil {
		t.Fatal(derr)
	}
	t.Cleanup(func() { m.stopLeaderWatch(id) })
	if fileExists(note(id)) {
		t.Errorf("the new session %s is noted as being stopped", id)
	}
	m.sweepOrphanScopes()
	for _, id := range []string{"c1", "c7"} {
		if fileExists(note(id)) {
			t.Errorf("the note of %s, whose scope has gone, is still there", id)
		}
	}
}
