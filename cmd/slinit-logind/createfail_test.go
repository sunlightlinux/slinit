package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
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
