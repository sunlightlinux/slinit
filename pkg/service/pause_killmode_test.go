package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// procState returns the state letter of pid from /proc, or 0 when the
// process is gone.
func procState(pid int) byte {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	if i := strings.LastIndexByte(string(b), ')'); i >= 0 && i+2 < len(b) {
		return b[i+2]
	}
	return 0
}

// waitProcState waits until pid is in state want.
func waitProcState(t *testing.T, pid int, want byte) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if procState(pid) == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid %d never reached state %c (now %q)", pid, want, procState(pid))
}

// startPausedPair starts a shell that runs script, waits for the pid the
// script writes to $PIDFILE's place, pauses the service and waits until
// both processes are stopped. script sees the file's path as $0.
func startPausedPair(t *testing.T, set *ServiceSet, name string, mode KillMode, newSession bool, script string) (svc *ProcessService, child int) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	svc = NewProcessService(set, name)
	svc.SetCommand([]string{"/bin/sh", "-c", script, pidFile})
	svc.SetStopTimeout(10 * time.Second)
	svc.Record().SetKillMode(mode)
	svc.SetNewSession(newSession)
	set.AddService(svc)

	set.StartService(svc)
	if got := waitForState(t, svc, StateStarted, 2*time.Second); got != StateStarted {
		t.Fatalf("expected STARTED, got %v", got)
	}
	pid := svc.PID()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(pidFile); err == nil {
			child, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if child <= 0 {
		t.Fatal("the service never wrote its child's pid")
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = syscall.Kill(child, syscall.SIGKILL)
		waitForState(t, svc, StateStopped, 2*time.Second)
	})
	// Let the shell reach its wait before the pause.
	time.Sleep(100 * time.Millisecond)
	if !set.PauseService(svc) {
		t.Fatal("Pause() on a running service returned false")
	}
	waitProcState(t, pid, 'T')
	waitProcState(t, child, 'T')
	return svc, child
}

// A pause SIGSTOPs the service's whole process group, but the stop of a
// paused service with kill-mode = process sent its SIGCONT to the main
// process alone. kill-mode = process leaves the group's other processes
// running on purpose; here they were left stopped, and the kernel, which
// sees a process group orphaned with stopped members when the main
// process exits, sent them SIGHUP: the helper meant to outlive the
// service died with it (and under new-session, where the kernel does not
// step in, stayed stopped for good).
func TestPausedGroupSurvivesStopKillModeProcess(t *testing.T) {
	set, _ := newTestSet()
	svc, child := startPausedPair(t, set, "paused-group-process", KillModeProcess, false,
		`/bin/sleep 300 & echo $! > "$0.tmp"; mv "$0.tmp" "$0"; wait`)

	set.StopService(svc)
	if got := waitForState(t, svc, StateStopped, 3*time.Second); got != StateStopped {
		t.Fatalf("paused service not stopped within 3s: state %v", got)
	}
	time.Sleep(200 * time.Millisecond)
	switch st := procState(child); st {
	case 'S', 'R':
	case 0:
		t.Errorf("kill-mode = process: the group's other process (pid %d) died with the paused service", child)
	default:
		t.Errorf("kill-mode = process: the group's other process (pid %d) is in state %c after the stop", child, st)
	}
}

// In a session of its own the kernel does not step in, and the helper
// stayed SIGSTOPped after the service was gone.
func TestPausedGroupContinuedOnStopNewSession(t *testing.T) {
	set, _ := newTestSet()
	svc, child := startPausedPair(t, set, "paused-group-session", KillModeProcess, true,
		`/bin/sleep 300 & echo $! > "$0.tmp"; mv "$0.tmp" "$0"; wait`)

	set.StopService(svc)
	if got := waitForState(t, svc, StateStopped, 3*time.Second); got != StateStopped {
		t.Fatalf("paused service not stopped within 3s: state %v", got)
	}
	time.Sleep(200 * time.Millisecond)
	if st := procState(child); st != 'S' && st != 'R' {
		t.Errorf("kill-mode = process, new-session: the group's other process (pid %d) is in state %q after the stop", child, st)
	}
}

// kill-mode = mixed is for a main process that ends its own children on
// the stop signal. With the children left SIGSTOPped they could not
// answer it, and the stop ran to the stop-timeout's SIGKILL.
func TestPausedGroupAnswersStopKillModeMixed(t *testing.T) {
	set, _ := newTestSet()
	svc, _ := startPausedPair(t, set, "paused-group-mixed", KillModeMixed, false,
		`/bin/sleep 300 & c=$!; trap 'kill $c; wait $c; exit 0' TERM; echo $c > "$0.tmp"; mv "$0.tmp" "$0"; wait`)

	begin := time.Now()
	set.StopService(svc)
	if got := waitForState(t, svc, StateStopped, 3*time.Second); got != StateStopped {
		t.Fatalf("paused kill-mode = mixed service not stopped within 3s (stop-timeout 10s): state %v", got)
	}
	t.Logf("stopped in %v", time.Since(begin))
}

// startPausedStarting starts a service that never signals readiness and
// pauses its process while the service is STARTING.
func startPausedStarting(t *testing.T, set *ServiceSet, name string, startTimeout, stopTimeout time.Duration) *ProcessService {
	t.Helper()
	svc := NewProcessService(set, name)
	svc.SetCommand([]string{"/bin/sleep", "30"})
	svc.SetReadyNotification(-1, "NOTIFY_FD")
	svc.SetStartTimeout(startTimeout)
	svc.SetStopTimeout(stopTimeout)
	set.AddService(svc)
	set.StartService(svc)
	deadline := time.Now().Add(2 * time.Second)
	for svc.PID() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	pid := svc.PID()
	if pid == 0 || svc.State() != StateStarting {
		t.Fatalf("pid %d, state %v; want a process, STARTING", pid, svc.State())
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		waitForState(t, svc, StateStopped, 2*time.Second)
	})
	if !set.PauseService(svc) {
		t.Fatal("Pause() on a starting service returned false")
	}
	waitProcStopped(t, pid)
	return svc
}

// A service paused while still STARTING and then stopped was sent the
// start's interrupt and no SIGCONT, unlike a STARTED one: the signal
// stayed pending in the stopped process, and the stop waited for the
// stop-timeout's SIGKILL, or with stop-timeout = 0 for good.
func TestPausedStartingServiceStops(t *testing.T) {
	for _, stopTimeout := range []time.Duration{10 * time.Second, 0} {
		set, _ := newTestSet()
		svc := startPausedStarting(t, set, "paused-starting", time.Minute, stopTimeout)
		set.StopService(svc)
		if got := waitForState(t, svc, StateStopped, 3*time.Second); got != StateStopped {
			t.Fatalf("stop-timeout %v: paused STARTING service not stopped within 3s: state %v", stopTimeout, got)
		}
	}
}

// The same when it is the start-timeout that gives the start up.
func TestPausedStartingServiceTimesOut(t *testing.T) {
	set, _ := newTestSet()
	svc := startPausedStarting(t, set, "paused-start-timeout", 300*time.Millisecond, 10*time.Second)
	if got := waitForState(t, svc, StateStopped, 3*time.Second); got != StateStopped {
		t.Fatalf("paused service past its start-timeout not stopped within 3s (stop-timeout 10s): state %v", got)
	}
}

// kill-mode = none sends no stop signal, and its branch of the stop
// returned before the SIGCONT too: a paused service stayed in state T
// until the stop-timeout's kill, and with stop-timeout = 0 was STOPPING
// for good, though its process would have ended by itself.
func TestPausedServiceStopsKillModeNone(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "paused-none")
	svc.SetCommand([]string{"/bin/sleep", "1"})
	svc.SetStopTimeout(0)
	svc.Record().SetKillMode(KillModeNone)
	set.AddService(svc)
	set.StartService(svc)
	if got := waitForState(t, svc, StateStarted, 2*time.Second); got != StateStarted {
		t.Fatalf("expected STARTED, got %v", got)
	}
	pid := svc.PID()
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		waitForState(t, svc, StateStopped, 2*time.Second)
	})
	if !set.PauseService(svc) {
		t.Fatal("Pause() on a running service returned false")
	}
	waitProcStopped(t, pid)

	set.StopService(svc)
	if got := waitForState(t, svc, StateStopped, 4*time.Second); got != StateStopped {
		t.Fatalf("paused kill-mode = none service still %v (process state %q): never continued", got, procState(pid))
	}
}

// pause is for a service that is up or coming up. Accepted while the
// service was STOPPING, it stopped the process after the stop's SIGCONT
// had gone: the stop then waited for the stop-timeout's kill, and with
// stop-timeout = 0 until someone sent `continue`.
func TestPauseRefusedWhileStopping(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "pause-stopping")
	svc.SetCommand([]string{"/bin/sh", "-c", `trap "" TERM; while :; do sleep 1; done`})
	svc.SetStopTimeout(time.Second)
	set.AddService(svc)
	set.StartService(svc)
	if got := waitForState(t, svc, StateStarted, 2*time.Second); got != StateStarted {
		t.Fatalf("expected STARTED, got %v", got)
	}
	pid := svc.PID()
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	time.Sleep(100 * time.Millisecond) // let the shell set its trap
	set.StopService(svc)
	if got := svc.State(); got != StateStopping {
		t.Fatalf("state %v after the stop of a process ignoring SIGTERM, want STOPPING", got)
	}
	if set.PauseService(svc) {
		t.Error("pause accepted for a service that is STOPPING")
	}
	if isPausedLocked(set, svc) {
		t.Error("IsPaused() true after a refused pause")
	}
	if got := waitForState(t, svc, StateStopped, 4*time.Second); got != StateStopped {
		t.Fatalf("expected STOPPED after stop-timeout, got %v", got)
	}
	// A stopped service has no process to pause, as before.
	if set.PauseService(svc) {
		t.Error("pause accepted for a stopped service")
	}
}
