package service

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// launchOnDemandFor starts svc, connects one client and returns the pid
// of the process launched for it.
func launchOnDemandFor(t *testing.T, set *ServiceSet, svc *ProcessService, sock string) int {
	t.Helper()
	set.StartService(svc)
	if got := waitState(t, svc, StateStarted, 2*time.Second); got != StateStarted {
		t.Fatalf("state = %v, want STARTED", got)
	}
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	deadline := time.Now().Add(3 * time.Second)
	for svc.PID() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	pid := svc.PID()
	if pid == 0 {
		t.Fatal("process never launched")
	}
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	return pid
}

// waitOnDemandProcessGone waits for pid to stop being the service's
// process and requires the service to be STARTED, its socket in place.
func waitOnDemandProcessGone(t *testing.T, svc *ProcessService, pid int, sock, what string) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for svc.PID() == pid && svc.State() == StateStarted && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if svc.PID() == pid {
		t.Fatalf("process %d still the service's after %s (state %v)", pid, what, svc.State())
	}
	if st := svc.State(); st != StateStarted {
		t.Errorf("state after %s = %v, want STARTED (listening)", what, st)
	}
	if fi, err := os.Stat(sock); err != nil || fi.Mode()&os.ModeSocket == 0 {
		t.Errorf("socket gone after %s: %v", what, err)
	}
}

// An on-demand launch that overran start-timeout was sent the
// start-timeout signal once, with no timer behind it: a process that
// ignored the signal stayed for good, never ready, the service's one
// process slot taken.
func TestOnDemandStartTimeoutEscalates(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "od.sock")
	set, _ := newTestSet()
	svc := newOnDemand(t, set, "od-start-timeout", sock,
		[]string{"/bin/sh", "-c", `trap "" INT; exec /bin/sleep 60`})
	svc.SetReadyNotification(-1, "NOTIFY_FD")
	svc.SetStartTimeout(200 * time.Millisecond)
	svc.SetStopTimeout(300 * time.Millisecond)
	defer stopAndWait(t, set, svc)

	pid := launchOnDemandFor(t, set, svc, sock)
	waitOnDemandProcessGone(t, svc, pid, sock, "start-timeout")
}

// The same for the watchdog: one watchdog signal, nothing after it.
func TestOnDemandWatchdogEscalates(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "od.sock")
	set, _ := newTestSet()
	svc := newOnDemand(t, set, "od-watchdog-ignored", sock,
		[]string{"/bin/sh", "-c", `trap "" ABRT; echo x >&$NOTIFY_FD; exec /bin/sleep 60`})
	svc.SetReadyNotification(-1, "NOTIFY_FD")
	svc.SetWatchdogTimeout(200 * time.Millisecond)
	svc.SetStopTimeout(300 * time.Millisecond)
	defer stopAndWait(t, set, svc)

	pid := launchOnDemandFor(t, set, svc, sock)
	waitOnDemandProcessGone(t, svc, pid, sock, "the watchdog")
}

// An unhealthy on-demand process is ended like one whose watchdog
// expired: the process goes, the service keeps listening. It used to
// stop the whole service and close its sockets.
func TestOnDemandUnhealthyProcessKeepsListening(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "od.sock")
	set, _ := newTestSet()
	svc := newOnDemand(t, set, "od-unhealthy", sock, []string{"/bin/sleep", "60"})
	svc.SetHealthCheck([]string{"/bin/false"}, 50*time.Millisecond, 300*time.Millisecond, 1, nil)
	defer stopAndWait(t, set, svc)

	pid := launchOnDemandFor(t, set, svc, sock)
	waitOnDemandProcessGone(t, svc, pid, sock, "the health check")
}

// An on-demand process that is unhealthy every time, with a client
// waiting, was ended and launched again without end when each round
// took longer than the socket trigger limit looks at (20 launches in 2
// seconds). Each such ending now counts against the service's restart
// limit, and at the limit the service fails as any restart-limited
// service does: stopped, sockets closed, a failure.
func TestOnDemandUnhealthyProcessIsRestartLimited(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "od.sock")
	set, _ := newTestSet()
	svc := newOnDemand(t, set, "od-unhealthy-loop", sock, []string{"/bin/sleep", "60"})
	// 300 ms a round: far slower than the trigger limit.
	svc.SetHealthCheck([]string{"/bin/false"}, 50*time.Millisecond, 300*time.Millisecond, 1, nil)
	svc.SetRestartLimits(time.Minute, 2)
	defer stopAndWait(t, set, svc)

	first := launchOnDemandFor(t, set, svc, sock)
	seen := map[int]bool{first: true}
	deadline := time.Now().Add(6 * time.Second)
	for svc.State() != StateStopped && time.Now().Before(deadline) {
		if pid := svc.PID(); pid > 0 {
			seen[pid] = true
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st := svc.State(); st != StateStopped {
		t.Fatalf("state %v after %d unhealthy processes with restart-limit-count = 2: the service is still relaunching", st, len(seen))
	}
	if len(seen) != 3 {
		t.Errorf("%d processes launched, want 3 (two endings allowed, the third fails the service)", len(seen))
	}
	// The sockets close after the state changes, under the same lock.
	set.queueMu.Lock()
	if _, err := os.Stat(sock); err == nil {
		t.Error("socket still there after the service failed")
	}
	failed, end := svc.Record().IsFailed(), svc.Record().stoppedAs()
	set.queueMu.Unlock()
	if !failed || end != endFailed {
		t.Errorf("IsFailed() = %v, stoppedAs() = %d; want a failure (failure-action applies)", failed, end)
	}
}
