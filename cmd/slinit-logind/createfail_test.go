package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// createFor is CreateSession for uid 0, with leader, on no seat.
func createFor(m *manager, leader uint32) (string, error) {
	id, _, _, _, _, _, _, _, derr := m.CreateSession(root, 0, leader,
		"login", "tty", "user", "", "", 0, "", "", false, "", "", nil)
	if derr != nil {
		return "", derr
	}
	return id, nil
}

// A leader that has exited by the time of the call used to get a session
// all the same, and the processes above it, or another session's gdm
// worker, were moved into its scope in its place: what started the
// login, a display manager or sshd, ended with the session.
func TestCreateSessionRefusesADeadLeader(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	// Not reaped, so it still has a parent in /proc to climb to.
	dead := exec.Command("true")
	if err := dead.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dead.Wait() })
	pid := uint32(dead.Process.Pid)
	if !settle(func() bool { return leaderExited(SessionRecord{LeaderPID: pid}) }) {
		t.Fatal("the helper did not exit")
	}
	id, err := createFor(m, pid)
	if err == nil {
		procs, _ := os.ReadFile(sessionScopePath(id) + "/cgroup.procs")
		t.Errorf("CreateSession for an exited leader %d made session %s, with process %s in its scope", pid, id, procs)
	} else if !strings.Contains(err.Error(), "no such process") {
		t.Errorf("CreateSession: %v", err)
	}
	if recs := loadSessionRecords(); len(recs) != 0 {
		t.Errorf("sessions left: %v", recs)
	}
}

// The same for one that exits while its session is being made: what has
// been written of the session goes again.
func TestCreateSessionLeaderDiesOnTheWay(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	leader := exec.Command("sleep", "60")
	if err := leader.Start(); err != nil {
		t.Fatal(err)
	}
	// Here a scope has a file in it, which no cgroup's rmdir minds.
	m.scopes = newScopeReaper(nil)
	m.scopes.rmdir = os.RemoveAll
	// The move waits at a FIFO for a reader, which comes once the leader
	// is dead.
	scope := sessionScopePath("c1")
	if err := os.MkdirAll(scope, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mkfifo(scope+"/cgroup.procs", 0o600); err != nil {
		t.Fatal(err)
	}
	read := make(chan struct{})
	go func() {
		defer close(read)
		for !fileExists(sessionFile("c1")) {
			time.Sleep(time.Millisecond)
		}
		_ = leader.Process.Kill()
		_ = leader.Wait()
		_, _ = os.ReadFile(scope + "/cgroup.procs")
	}()
	id, err := createFor(m, uint32(leader.Process.Pid))
	<-read
	if err == nil {
		t.Errorf("made session %s for a leader that died on the way", id)
	}
	if recs := loadSessionRecords(); len(recs) != 0 || fileExists(compatSessionFile("c1")) {
		t.Errorf("left of the refused session: %v", recs)
	}
	if fileExists(scope) {
		t.Error("the scope of the refused session is left")
	}
}

// Only the leader is moved. The cgroup file system here is a plain tmpfs
// where no process ever arrives, which is what a write the kernel refused
// looks like: the processes above the leader are not the session's.
func TestCreateSessionMovesOnlyTheLeader(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	leader := nsLeader(t)
	id, err := createFor(m, leader)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(sessionScopePath(id) + "/cgroup.procs")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(b), strconv.Itoa(int(leader)); got != want {
		t.Errorf("last process moved into %s is %s (%s), want the leader %s", id, got, procComm(atou32(got)), want)
	}
	if derr := m.releaseSession(id); derr != nil {
		t.Fatal(derr)
	}
}

func atou32(s string) uint32 {
	n, _ := strconv.ParseUint(s, 10, 32)
	return uint32(n)
}

// A record that cannot be written makes no session: the leader must stay
// where it was, and neither a scope nor half a record be left.
func TestCreateSessionUndoneWhenTheRecordFails(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	// The id to come, with its record's name taken by a directory.
	if err := os.MkdirAll(sessionFile("c1")+".tmp/x", 0o755); err != nil {
		t.Fatal(err)
	}
	if id, err := createFor(m, nsLeader(t)); err == nil {
		t.Fatalf("made session %s without a record", id)
	}
	if b, err := os.ReadFile(sessionScopePath("c1") + "/cgroup.procs"); err == nil {
		t.Errorf("no session, but process %s was moved into its scope", b)
	}
	if fileExists(sessionScopePath("c1")) {
		t.Error("the scope of the refused session is left")
	}
}

// What a failed write leaves of its temporary file is removed: on a full
// /run it would hold the space the next attempt needs.
func TestWriteJSONAtomicLeavesNoTemporary(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/c1.json"
	if err := os.MkdirAll(path+"/x", 0o755); err != nil { // a rename onto it fails
		t.Fatal(err)
	}
	if err := writeJSONAtomic(path, SessionRecord{ID: "c1"}); err == nil {
		t.Fatal("writeJSONAtomic replaced a directory")
	}
	if fileExists(path + ".tmp") {
		t.Error("the temporary file is left")
	}
}

// A pidfd whose process has been reaped is the same refusal, as in systemd
// (pidref_set_pidfd: ESRCH), not a bad argument; a descriptor that is no
// pidfd at all is ENOTTY there.
func TestCreateSessionWithPIDFDOfAReapedLeader(t *testing.T) {
	m := usersBus(t)
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if err != nil {
		t.Skipf("no pidfd_open: %v", err)
	}
	defer unix.Close(fd)
	null, err := os.Open("/dev/null")
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	for _, c := range []struct {
		what string
		fd   int
		want string
	}{
		{"a reaped leader", fd, "org.freedesktop.DBus.Error.UnixProcessIdUnknown"},
		{"/dev/null", int(null.Fd()), "System.Error.ENOTTY"},
	} {
		_, _, _, _, _, _, _, _, derr := m.CreateSessionWithPIDFD(root, 1000, dbus.UnixFD(c.fd),
			"login", "tty", "user", "", "", 0, "", "", false, "", "", 0, nil)
		if derr == nil || derr.Name != c.want {
			t.Errorf("%s: %v, want %s", c.what, derr, c.want)
		}
	}
}

// The number read from the pidfd is all createSession goes by: a leader
// that dies in the meantime can leave it to another process, which would
// then lead the session. So the pidfd is asked again at the end, as over
// Varlink. (Here the leader dies and is reaped just before that.)
func TestCreateSessionWithPIDFDLeaderGoneMeanwhile(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	if err != nil {
		t.Skipf("no pidfd_open: %v", err)
	}
	defer unix.Close(fd)
	orig := leaderStillPinned
	leaderStillPinned = func(fd int, pid uint32) bool {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return orig(fd, pid)
	}
	t.Cleanup(func() { leaderStillPinned = orig })
	id, _, _, _, _, _, _, _, derr := m.CreateSessionWithPIDFD(root, 0, dbus.UnixFD(fd),
		"login", "tty", "user", "", "", 0, "", "", false, "", "", 0, nil)
	if derr == nil || derr.Name != "org.freedesktop.DBus.Error.UnixProcessIdUnknown" {
		t.Errorf("session %q, %v; want UnixProcessIdUnknown", id, derr)
	}
	if recs := loadSessionRecords(); len(recs) != 0 {
		t.Errorf("sessions left: %v", recs)
	}
}
