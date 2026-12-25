package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// osThreads is the number of OS threads in this process.
func osThreads(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Skipf("no /proc/self/status: %v", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == "Threads:" {
			n, _ := strconv.Atoi(f[1])
			return n
		}
	}
	t.Fatal("no Threads: line in /proc/self/status")
	return 0
}

// openFDs is the number of descriptors open in this process.
func openFDs(t *testing.T) int {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skipf("no /proc/self/fd: %v", err)
	}
	return len(ents)
}

// liveLeader starts a process that stands in for a session leader.
func liveLeader(t *testing.T) uint32 {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn helper: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return uint32(cmd.Process.Pid)
}

// settle polls cond for up to 5s.
func settle(cond func() bool) bool {
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// The leader watch used to park one goroutine in poll(2) per session, and
// a goroutine in a system call holds an OS thread: a server with hundreds
// of SSH logins held hundreds of threads in logind, each a task counted
// against RLIMIT_NPROC and pids.max. At the limit the Go runtime's next
// pthread_create fails and logind aborts, taking every login with it.
func TestLeaderWatchesDoNotHoldThreads(t *testing.T) {
	m := usersBus(t)
	leader := liveLeader(t)
	before := osThreads(t)
	const n = 300
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("c%d", 100+i)
		withSession(t, id, 1000)
		m.watchSessionLeader(id, leader, 0)
	}
	// Give every watcher time to reach its wait.
	time.Sleep(500 * time.Millisecond)
	after := osThreads(t)
	t.Logf("threads: %d before, %d with %d leader watches", before, after, n)
	if after-before > 32 {
		t.Errorf("%d leader watches added %d OS threads; the watch must wait in the netpoller", n, after-before)
	}
	for i := 0; i < n; i++ {
		_ = m.releaseSession(fmt.Sprintf("c%d", 100+i))
	}
}

// ReleaseSession (pam_close_session) must end the session's leader watch.
// It did not: the goroutine and its pidfd stayed until the leader exited,
// and a leader that outlives its session (a daemonised process, a nohup'd
// job) kept them for good, one more with every login.
func TestReleaseSessionCancelsLeaderWatch(t *testing.T) {
	// With the GC off no finalizer can close a leaked *os.File for us.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	m := usersBus(t)
	leader := liveLeader(t)
	time.Sleep(50 * time.Millisecond)
	baseG, baseFD := runtime.NumGoroutine(), openFDs(t)
	const n = 50
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("c%d", 500+i)
		withSession(t, id, 1000)
		m.watchSessionLeader(id, leader, 0)
	}
	if !settle(func() bool { return openFDs(t) >= baseFD+n }) {
		t.Fatalf("watches armed: %d fds, want at least %d", openFDs(t), baseFD+n)
	}
	for i := 0; i < n; i++ {
		if err := m.releaseSession(fmt.Sprintf("c%d", 500+i)); err != nil {
			t.Fatalf("releaseSession: %v", err)
		}
	}
	ok := settle(func() bool { return runtime.NumGoroutine() <= baseG && openFDs(t) <= baseFD })
	if !ok {
		t.Errorf("after releasing %d sessions whose leader lives on: %d goroutines (baseline %d), %d fds (baseline %d)",
			n, runtime.NumGoroutine(), baseG, openFDs(t), baseFD)
	}
}

// A watch still releases the session when its leader exits.
func TestLeaderExitStillReleasesSession(t *testing.T) {
	m := usersBus(t)
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn helper: %v", err)
	}
	withSession(t, "c42", 1000)
	m.watchSessionLeader("c42", uint32(cmd.Process.Pid), 0)
	time.Sleep(100 * time.Millisecond)
	if !fileExists(sessionFile("c42")) {
		t.Fatal("session released while its leader lives")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if !settle(func() bool { return !fileExists(sessionFile("c42")) }) {
		t.Error("session not released after its leader exited")
	}
	// Let releaseSession finish before the test's state root goes away.
	sessionMu.Lock()
	sessionMu.Unlock() //lint:ignore SA2001 a barrier, not a critical section
}

// A getty that logs a user in by itself asks for a session on the VT
// milliseconds after the last one's leader died, possibly before the
// leader watch has run: the VT must be free by then, not SessionBusy,
// which pam_slinit takes as "nothing to open" and leaves the login
// without a session. No watch is armed here, as if it had not woken yet.
func TestDeadLeaderDoesNotHoldItsVT(t *testing.T) {
	m := userMgrWorld(t, -1)
	compatRoot0 := compatRoot
	compatRoot = t.TempDir()
	t.Cleanup(func() { compatRoot = compatRoot0 })

	dead := exec.Command("sleep", "60")
	if err := dead.Start(); err != nil {
		t.Skipf("cannot spawn helper: %v", err)
	}
	_ = dead.Process.Kill()
	_ = dead.Wait()
	zombie := exec.Command("true")
	if err := zombie.Start(); err != nil {
		t.Skipf("cannot spawn helper: %v", err)
	}
	t.Cleanup(func() { _ = zombie.Wait() })
	live := liveLeader(t)
	if !settle(func() bool { return leaderExited(SessionRecord{LeaderPID: uint32(zombie.Process.Pid)}) }) {
		t.Error("a leader that exited and was not reaped counts as running")
	}
	for _, tc := range []struct {
		name  string
		rec   SessionRecord
		class string
		want  string
	}{
		{"reaped", SessionRecord{LeaderPID: uint32(dead.Process.Pid), VTNr: 1}, "user", ""},
		{"zombie", SessionRecord{LeaderPID: uint32(zombie.Process.Pid), VTNr: 1}, "user", ""},
		{"running", SessionRecord{LeaderPID: live, LeaderPIDFDID: pidfdID(live), VTNr: 1}, "user", busyVT},
		{"no leader on record", SessionRecord{VTNr: 1}, "user", busyVT},
	} {
		tc.rec.ID, tc.rec.UserID, tc.rec.SeatID, tc.rec.Class = "c1", 1000, "seat0", "user"
		putSession(t, tc.rec)
		m.releaseEndedOnVT("seat0", 1, tc.class)
		if got := busyReason(0, "seat0", 1, tc.class, loadSessionRecords()); got != tc.want {
			t.Errorf("%s: busyReason = %q, want %q", tc.name, got, tc.want)
		}
	}
	if id := pidfdID(live); id != 0 && !leaderExited(SessionRecord{LeaderPID: live, LeaderPIDFDID: id + 1}) {
		t.Error("another process with the leader's pid counts as the leader")
	}
	// Another VT's session is left to its own watch.
	putSession(t, SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, LeaderPID: uint32(dead.Process.Pid)})
	m.releaseEndedOnVT("seat0", 1, "user")
	if !fileExists(sessionFile("c2")) {
		t.Error("the session on another VT was released")
	}
}

// The same through CreateSession itself, in a user namespace.
func TestCreateSessionOnTheVTOfADeadLeader(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	onSeat0(t)
	dead := exec.Command("sleep", "60")
	if err := dead.Start(); err != nil {
		t.Fatal(err)
	}
	_ = dead.Process.Kill()
	_ = dead.Wait()
	putSession(t, SessionRecord{ID: "c7", UserID: 0, SeatID: "seat0", VTNr: 1, TTY: "tty1", Class: "user",
		LeaderPID: uint32(dead.Process.Pid)})
	id, _, _, _, _, _, _, _, derr := m.CreateSession(root, 0, nsLeader(t),
		"login", "tty", "user", "", "seat0", 1, "tty1", "", false, "", "", nil)
	if derr != nil {
		t.Fatalf("CreateSession: %v", derr)
	}
	if fileExists(sessionFile("c7")) {
		t.Error("the dead session is still there")
	}
	// Ended here, not by its leader's death in the cleanups.
	if derr := m.releaseSession(id); derr != nil {
		t.Fatal(derr)
	}
}

// A leader that could not be watched, with no descriptor free, is tried
// again: its session stayed after it was killed, until the daemon restarted.
func TestLeaderWatchIsTriedAgain(t *testing.T) {
	m := usersBus(t)
	defer func(d time.Duration) { leaderWatchRetry = d }(leaderWatchRetry)
	leaderWatchRetry = time.Millisecond
	var tries atomic.Int32
	defer func() { openLeaderWatch = openPidWatch }()
	openLeaderWatch = func(pid uint32) (*os.File, error) {
		if tries.Add(1) <= 3 {
			return nil, unix.EMFILE
		}
		return openPidWatch(pid)
	}
	watched := func(id string) bool {
		m.leaderMu.Lock()
		defer m.leaderMu.Unlock()
		return m.leaderWatches[id] != nil
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn helper: %v", err)
	}
	withSession(t, "c700", 1000)
	m.watchSessionLeader("c700", uint32(cmd.Process.Pid), 0)
	ok := settle(func() bool { return watched("c700") })
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if !ok {
		t.Fatalf("the leader is not watched after %d tries", tries.Load())
	}
	if !settle(func() bool { return !fileExists(sessionFile("c700")) }) {
		t.Error("the session is still there without its leader")
	}
	// Not for a session that has ended since: nothing would close the watch.
	withSession(t, "c701", 1000)
	if err := m.releaseSession("c701"); err != nil {
		t.Fatal(err)
	}
	m.rewatchLeader("c701", liveLeader(t), 0)
	if watched("c701") {
		t.Error("the leader of a session that has ended is watched")
	}
}
