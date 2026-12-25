package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestWaitForPidExitReturnsOnExit is the core of session reaping: a
// session whose leader died used to stay registered forever, which is
// what wedges gdm (it sees a greeter still listed on seat0 and refuses
// to start a replacement).
func TestWaitForPidExitReturnsOnExit(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot spawn helper: %v", err)
	}
	pid := uint32(cmd.Process.Pid)

	done := make(chan error, 1)
	go func() { done <- waitForPidExit(pid) }()

	// Must still be blocked while the process lives.
	select {
	case err := <-done:
		t.Fatalf("waitForPidExit returned early: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("waitForPidExit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("waitForPidExit did not return after the process exited")
	}
}

// TestWaitForPidExitDeadPid pins the error the caller branches on:
// reapDeadSessions treats ESRCH as "reap now", not "skip".
func TestWaitForPidExitDeadPid(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skipf("cannot spawn helper: %v", err)
	}
	pid := uint32(cmd.Process.Pid)

	err := waitForPidExit(pid)
	if err != unix.ESRCH {
		if _, serr := os.Stat(fmt.Sprintf("/proc/%d", pid)); serr == nil {
			t.Skipf("pid %d is in use again", pid)
		}
		t.Errorf("pid %d is gone, got %v, want ESRCH", pid, err)
	}
}

// Kill(who="leader") used to write cgroup.kill — SIGKILL to the whole
// session, whatever signal was asked for — and any other who was taken
// as "all". systemd signals the leader alone with the signal given, and
// refuses a who that is neither "leader" nor "all" (bus_session_method_kill).
func TestKillSessionLeaderSignalsOnlyTheLeader(t *testing.T) {
	m := usersBus(t)
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	defer cmd.Process.Kill()
	// The leader must be found in the session's scope; the test's own
	// cgroup stands in for it.
	cg := procCgroup(uint32(cmd.Process.Pid))
	if cg == "" || cg == "?" || cg == "/" {
		t.Skipf("no usable unified cgroup for the helper (%q)", cg)
	}
	rec := SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0",
		LeaderPID: uint32(cmd.Process.Pid), Scope: "/sys/fs/cgroup" + cg}
	if err := writeJSONAtomic(sessionFile("c1"), rec); err != nil {
		t.Fatal(err)
	}

	for _, who := range []string{"bogus", "cgroup", "Leader"} {
		if err := m.killSession("c1", who, int32(syscall.SIGTERM)); err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
			t.Errorf("Kill(who=%q): %v, want InvalidArgs", who, err)
		}
	}
	if err := m.killSession("c1", "leader", int32(syscall.SIGTERM)); err != nil {
		t.Fatalf("Kill(leader, SIGTERM): %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Kill(leader, SIGTERM) did not signal the leader")
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Errorf("leader ended with %v, want killed by SIGTERM", cmd.ProcessState)
	}
}

// A leader that has moved to a child cgroup made in the scope is still
// the session's, as it is to Kill(who="all").
func TestKillSessionLeaderInAChildCgroup(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	// The parent of the test's own cgroup stands in for the scope.
	parent := filepath.Dir(procCgroup(uint32(cmd.Process.Pid)))
	if parent == "." || parent == "/" {
		t.Skip("the test's cgroup has no parent below the root")
	}
	rec := SessionRecord{ID: "c1", UserID: 1000, LeaderPID: uint32(cmd.Process.Pid), Scope: "/sys/fs/cgroup" + parent}
	// A scope whose name only begins the same is another one's.
	other := rec
	other.Scope = rec.Scope[:len(rec.Scope)-1]
	if err := killLeader(other, int32(syscall.SIGTERM)); err == nil {
		t.Errorf("Kill(leader) took a process outside %s for the session's", other.Scope)
	}
	if err := killLeader(rec, int32(syscall.SIGTERM)); err != nil {
		t.Errorf("Kill(leader) of a leader in a child cgroup: %v", err)
	}
}

// The record keeps a bare pid. After the leader exits the pid can be
// handed to another process; KillSession(leader) must not signal it.
// Here the "leader" pid is a live process outside the session's scope,
// as a recycled pid would be.
func TestKillSessionLeaderRefusesAPidOutsideTheSession(t *testing.T) {
	m := usersBus(t)
	outsideEverySession(t)
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start sleep: %v", err)
	}
	defer cmd.Process.Kill()
	rec := SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0",
		LeaderPID: uint32(cmd.Process.Pid), Scope: "/sys/fs/cgroup/c2"}
	if err := writeJSONAtomic(sessionFile("c2"), rec); err != nil {
		t.Fatal(err)
	}
	if err := m.killSession("c2", "leader", int32(syscall.SIGTERM)); err == nil {
		t.Error("Kill(leader) signalled a pid that is not in the session's scope")
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
		t.Fatal("the process outside the session was killed")
	case <-time.After(300 * time.Millisecond):
	}
}
