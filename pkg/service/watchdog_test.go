package service

import (
	"os"
	"testing"
	"time"
)

// TestWatchdogKeepalivesKeepServiceRunning runs a shell that sends an
// initial readiness byte and then keeps writing to the same fd every
// 50 ms. The watchdog timeout is 300 ms — well above the keepalive
// interval — so the service must stay STARTED for the duration of the
// test without being restarted.
func TestWatchdogKeepalivesKeepServiceRunning(t *testing.T) {
	set, _ := newTestSet()

	svc := NewProcessService(set, "wd-keepalive")
	svc.SetCommand([]string{"/bin/sh", "-c",
		"echo ready >&3; while :; do sleep 0.05; printf p >&3; done"})
	svc.SetReadyNotification(3, "")
	svc.SetWatchdogTimeout(300 * time.Millisecond)
	svc.SetStartTimeout(2 * time.Second)
	set.AddService(svc)

	set.StartService(svc)

	// Wait for readiness
	time.Sleep(300 * time.Millisecond)
	if svc.State() != StateStarted {
		t.Fatalf("expected STARTED after readiness, got %v", svc.State())
	}

	// Hold for ~3 timeout windows. With 50 ms keepalives the watchdog
	// must never expire.
	time.Sleep(900 * time.Millisecond)
	if svc.State() != StateStarted {
		t.Errorf("expected STARTED after keepalive period, got %v (watchdog fired spuriously)",
			svc.State())
	}

	set.StopService(svc)
	time.Sleep(500 * time.Millisecond)
}

// TestWatchdogTimeoutTriggersRestart runs a process that signals
// readiness once and then goes silent. The watchdog must fire and
// trigger Stop(false), which leaves the service in STOPPED (no restart
// policy is configured by default in NewProcessService).
func TestWatchdogTimeoutTriggersRestart(t *testing.T) {
	set, _ := newTestSet()

	svc := NewProcessService(set, "wd-miss")
	// Keep fd 3 open in the child so the parent's Read blocks rather
	// than seeing EOF — the watchdog timeout itself must drive the
	// test outcome.
	svc.SetCommand([]string{"/bin/sh", "-c", "echo ready >&3; sleep 60"})
	svc.SetReadyNotification(3, "")
	svc.SetWatchdogTimeout(500 * time.Millisecond)
	svc.SetStartTimeout(2 * time.Second)
	set.AddService(svc)

	set.StartService(svc)

	// Wait briefly to confirm we hit STARTED before the watchdog fires.
	time.Sleep(150 * time.Millisecond)
	if svc.State() != StateStarted {
		t.Fatalf("expected STARTED after readiness, got %v", svc.State())
	}

	// Wait past the watchdog timeout + state-machine processing slack.
	time.Sleep(900 * time.Millisecond)

	state := svc.State()
	if state != StateStopped && state != StateStopping {
		t.Errorf("expected STOPPED/STOPPING after watchdog miss, got %v", state)
	}
}

// TestWatchdogClosedOnStop ensures the watchdog goroutine releases its
// pipe and channels when the service is stopped explicitly. Mostly a
// regression guard against goroutine leaks.
func TestWatchdogClosedOnStop(t *testing.T) {
	set, _ := newTestSet()

	svc := NewProcessService(set, "wd-stop")
	svc.SetCommand([]string{"/bin/sh", "-c",
		"echo ready >&3; while :; do sleep 0.05; printf p >&3; done"})
	svc.SetReadyNotification(3, "")
	svc.SetWatchdogTimeout(500 * time.Millisecond)
	set.AddService(svc)

	set.StartService(svc)
	time.Sleep(300 * time.Millisecond)
	if svc.State() != StateStarted {
		t.Fatalf("expected STARTED, got %v", svc.State())
	}

	set.StopService(svc)
	time.Sleep(500 * time.Millisecond)

	if svc.State() != StateStopped {
		t.Errorf("expected STOPPED after explicit stop, got %v", svc.State())
	}
	// Internal references should have been cleared by stopWatchdogWatcher.
	if svc.watchdogStop != nil {
		t.Error("watchdogStop not cleared on Stop")
	}
}

// TestNoWatchdogDoesNotChangeReadySemantics is a regression test: a
// service without watchdog-timeout configured must keep the original
// dinit-compatible "single-shot ready" behavior. The service signals
// readiness, closes its end of the pipe, and lives indefinitely —
// the parent must NOT keep the pipe open or arm any timer.
func TestNoWatchdogDoesNotChangeReadySemantics(t *testing.T) {
	set, _ := newTestSet()

	svc := NewProcessService(set, "no-wd")
	svc.SetCommand([]string{"/bin/sh", "-c", "echo ready >&3; sleep 60"})
	svc.SetReadyNotification(3, "")
	// No SetWatchdogTimeout call.
	set.AddService(svc)

	set.StartService(svc)
	time.Sleep(300 * time.Millisecond)
	if svc.State() != StateStarted {
		t.Fatalf("expected STARTED, got %v", svc.State())
	}

	// Hold for several hundred ms; with no watchdog there is nothing
	// armed against the silent service.
	time.Sleep(500 * time.Millisecond)
	if svc.State() != StateStarted {
		t.Errorf("expected STARTED with no watchdog, got %v", svc.State())
	}

	set.StopService(svc)
	time.Sleep(500 * time.Millisecond)
}

// TestWatchdogTriggersRestartOnFailure regression-tests the path where
// a watchdog miss must respect the configured restart policy. Previous
// behavior went through Stop(false), which clobbered desired=Stopped
// when requiredBy was 0 (e.g. soft waits-for activation), and Release()
// further sealed the fate by preventing the post-exit restart in
// Stopped(). The fix evaluates the policy in fireWatchdogStop and
// passes withRestart through to doStop so desired stays at Started.
func TestWatchdogTriggersRestartOnFailure(t *testing.T) {
	set, _ := newTestSet()
	tmp, err := os.CreateTemp("", "wd-starts-*")
	if err != nil {
		t.Fatal(err)
	}
	tmp.Close()
	defer os.Remove(tmp.Name())

	svc := NewProcessService(set, "wd-restart")
	svc.SetCommand([]string{"/bin/sh", "-c",
		// echo, not a bare `printf r`: readiness is the newline since
		// 3.3.0, matching s6, and echo supplies one. The byte was
		// incidental to this test, which is about the watchdog arming
		// after readiness rather than the protocol. echo also matches
		// what slinit-service(5) now tells operators to write, and it
		// avoids the question of whose escape a "\n" belongs to — in Go
		// source that is a real newline inside the shell's quotes, which
		// happens to work and reads like something else entirely.
		"date +%s%N >> " + tmp.Name() + "; echo r >&3; sleep 60"})
	svc.SetReadyNotification(3, "")
	svc.SetWatchdogTimeout(300 * time.Millisecond)
	svc.SetStartTimeout(2 * time.Second)
	svc.SetAutoRestart(RestartOnFailure)
	svc.SetRestartLimits(time.Minute, 5)
	svc.SetRestartDelay(50 * time.Millisecond)
	// The stop at the end can come while the second start is not READY yet,
	// and interrupts it with SIGINT. A shell that gets one while a command
	// of its own (date) ends normally goes on to the next, so only the
	// SIGKILL at the stop timeout ends it: by default later than the
	// cleanup waits.
	svc.SetStopTimeout(500 * time.Millisecond)
	set.AddService(svc)
	// The test returns as soon as the second start is seen, with that
	// instance still running; without a stop its `sleep 60` outlived the
	// test run (found by counting leftover processes after
	// `go test ./pkg/service/`).
	t.Cleanup(func() {
		set.StopService(svc)
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if svc.State() == StateStopped {
				return
			}
		}
		t.Errorf("service did not stop at cleanup: %v", svc.State())
	})

	begin := time.Now()
	set.StartService(svc)

	// First start + watchdog fires (~300ms) + SIGTERM exit + restart.
	// Polled up to a deadline rather than one fixed 2.5 s sleep, which
	// failed about one run in ten in 2026-10 and passed 100 of 100 by
	// 2026-11-02 (idle, 16 busy CPUs, GOMAXPROCS=1, -race): a slow
	// machine no longer fails it, and a watchdog that never fires still
	// does, after the deadline. The time to the second start is logged
	// so a failure comes with a figure.
	count := func() (int, string) {
		data, _ := os.ReadFile(tmp.Name())
		n := 0
		for _, b := range data {
			if b == '\n' {
				n++
			}
		}
		return n, string(data)
	}
	deadline := begin.Add(15 * time.Second)
	for {
		starts, data := count()
		if starts >= 2 {
			t.Logf("second start %v after the first was requested", time.Since(begin).Round(time.Millisecond))
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected >=2 starts within 15s, got %d (file=%q): the watchdog did not restart the service", starts, data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestHasWatchdogAccessor(t *testing.T) {
	set, _ := newTestSet()

	svc := NewProcessService(set, "wd-acc")
	if svc.HasWatchdog() {
		t.Error("HasWatchdog() = true before SetWatchdogTimeout")
	}
	svc.SetWatchdogTimeout(time.Second)
	if !svc.HasWatchdog() {
		t.Error("HasWatchdog() = false after SetWatchdogTimeout")
	}
	if svc.WatchdogTimeout() != time.Second {
		t.Errorf("WatchdogTimeout() = %v, want 1s", svc.WatchdogTimeout())
	}
}
