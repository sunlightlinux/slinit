package service

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// EXTEND_TIMEOUT_USEC= pushes a running start timeout back to now+N,
// never earlier than it was, and does nothing with no timeout running.
func TestExtendTimeout(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "slow")

	set.queueMu.Lock()
	s.armTimer(time.Second, timerStartTimeout)
	before := s.timerDeadline
	set.queueMu.Unlock()

	s.extendTimeout(time.Minute)
	set.queueMu.Lock()
	after, purpose := s.timerDeadline, s.timerPurpose
	set.queueMu.Unlock()
	if purpose != timerStartTimeout || after.Sub(before) < 50*time.Second {
		t.Errorf("deadline moved %v (purpose %v), want about a minute later", after.Sub(before), purpose)
	}

	// Asking for less than is left changes nothing.
	s.extendTimeout(time.Millisecond)
	set.queueMu.Lock()
	if !s.timerDeadline.Equal(after) {
		t.Error("a shorter extension moved the deadline earlier")
	}
	s.cancelTimer()
	set.queueMu.Unlock()

	// No timeout running: nothing is armed.
	s.extendTimeout(time.Minute)
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	if s.processTimer != nil {
		t.Error("an extension armed a timer where none ran")
	}
}

func TestParseExtendTimeout(t *testing.T) {
	m := process.ParseNotifyMessage([]byte("EXTEND_TIMEOUT_USEC=30000000\nSTATUS=migrating"))
	if m.ExtendTimeout != 30*time.Second || m.Status != "migrating" {
		t.Errorf("parsed %v %q", m.ExtendTimeout, m.Status)
	}
	if m := process.ParseNotifyMessage([]byte("EXTEND_TIMEOUT_USEC=-5")); m.ExtendTimeout != 0 {
		t.Errorf("a negative extension parsed as %v", m.ExtendTimeout)
	}
}

func TestParseWatchdogNotify(t *testing.T) {
	m := process.ParseNotifyMessage([]byte("WATCHDOG=trigger\nWATCHDOG_USEC=5000000"))
	if !m.WatchdogTrigger || m.Watchdog || m.WatchdogUSec != 5*time.Second || !m.HasWatchdogUSec {
		t.Errorf("parsed trigger=%v keepalive=%v usec=%v", m.WatchdogTrigger, m.Watchdog, m.WatchdogUSec)
	}
	if m := process.ParseNotifyMessage([]byte("WATCHDOG_USEC=0")); !m.HasWatchdogUSec || m.WatchdogUSec != 0 {
		t.Errorf("WATCHDOG_USEC=0 (off) parsed as %v/%v", m.WatchdogUSec, m.HasWatchdogUSec)
	}
	if m := process.ParseNotifyMessage([]byte("WATCHDOG_USEC=x")); m.HasWatchdogUSec {
		t.Error("WATCHDOG_USEC=x accepted")
	}
}

// WATCHDOG_USEC= is kept however early it comes (before the watcher
// exists, as with READY=1 in the same datagram) and survives until the
// next process; WATCHDOG_USEC=0 means off, not "the configured one".
func TestWatchdogOverrideKeptEarly(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "wd")
	s.SetWatchdogTimeout(time.Minute)
	if d := effectiveWatchdog(time.Minute, s.watchdogUSec.Load()); d != time.Minute {
		t.Fatalf("no override: %v", d)
	}
	s.overrideWatchdog(2 * time.Second)
	if d := effectiveWatchdog(time.Minute, s.watchdogUSec.Load()); d != 2*time.Second {
		t.Errorf("override before the watcher: %v", d)
	}
	s.overrideWatchdog(0)
	if d := effectiveWatchdog(time.Minute, s.watchdogUSec.Load()); d != 0 {
		t.Errorf("WATCHDOG_USEC=0: %v, want off", d)
	}
}

// WATCHDOG=trigger with no process does nothing and does not panic.
func TestForceWatchdogWithoutProcess(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "nowd")
	s.forceWatchdog()
	if s.stopReason == ReasonTerminated {
		t.Error("acted on a service with no process")
	}
}

// EXTEND_TIMEOUT_USEC= also pushes back runtime-max while the service
// runs, as systemd's service_extend_timeout does.
func TestExtendTimeoutRuntimeMax(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "capped")
	set.queueMu.Lock()
	fired := make(chan struct{}, 1)
	s.runtimeMaxTimer = time.AfterFunc(200*time.Millisecond, func() { fired <- struct{}{} })
	s.runtimeMaxUntil = time.Now().Add(200 * time.Millisecond)
	set.queueMu.Unlock()

	s.extendTimeout(time.Second)
	select {
	case <-fired:
		t.Fatal("runtime-max fired at its old time")
	case <-time.After(500 * time.Millisecond):
	}
	select {
	case <-fired:
	case <-time.After(2 * time.Second):
		t.Fatal("runtime-max never fired after the extension")
	}
}

// STATUS= is kept and shown as StatusText, as systemctl show has it.
func TestNotifyStatusShown(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	svc := NewProcessService(set, "talker")
	set.AddService(svc)
	if strings.Contains(RenderShow(svc), "StatusText=") {
		t.Error("StatusText before any STATUS=")
	}
	svc.Record().handleNotify(process.NotifyMessage{Status: "Processing 3 requests", HasStatus: true}, nil)
	if got := svc.Record().NotifyStatus(); got != "Processing 3 requests" {
		t.Errorf("NotifyStatus = %q", got)
	}
	if !strings.Contains(RenderShow(svc), "\nStatusText=Processing 3 requests\n") {
		t.Error("show has no StatusText line")
	}
}

// RESTART_RESET=1 brings the backoff back to restart-delay while the
// service runs, and is ignored while it is stopped.
func TestRestartReset(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "flappy")
	s.restartDelay = time.Second
	s.backoffRestarts = 4
	s.currentRestartDelay = 8 * time.Second

	s.resetRestartBackoff() // stopped: ignored, as systemd
	if s.backoffRestarts != 4 {
		t.Fatal("reset while stopped")
	}
	s.state.Store(StateStarted)
	if m := process.ParseNotifyMessage([]byte("RESTART_RESET=1")); !m.RestartReset {
		t.Fatal("RESTART_RESET=1 not parsed")
	}
	s.resetRestartBackoff()
	if s.backoffRestarts != 0 || s.currentRestartDelay != time.Second {
		t.Errorf("after reset: restarts=%d delay=%v", s.backoffRestarts, s.currentRestartDelay)
	}
}

// ERRNO= and BUSERROR= are kept and shown as StatusErrno and
// StatusBusError; ERRNO=0 clears the errno.
func TestNotifyErrorShown(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	svc := NewProcessService(set, "failing")
	set.AddService(svc)
	svc.Record().handleNotify(process.ParseNotifyMessage([]byte("ERRNO=2\nBUSERROR=org.freedesktop.DBus.Error.TimedOut")), nil)
	show := RenderShow(svc)
	if !strings.Contains(show, "\nStatusErrno=2\n") || !strings.Contains(show, "\nStatusBusError=org.freedesktop.DBus.Error.TimedOut\n") {
		t.Errorf("show lacks the error lines:\n%s", show)
	}
	svc.Record().handleNotify(process.ParseNotifyMessage([]byte("ERRNO=0")), nil)
	if e, _ := svc.Record().NotifyError(); e != 0 {
		t.Errorf("ERRNO=0 left errno %d", e)
	}
	if m := process.ParseNotifyMessage([]byte("ERRNO=-1")); m.HasErrno {
		t.Error("ERRNO=-1 accepted")
	}
}

// WATCHDOG=trigger during STARTING does nothing: the stop of a starting
// service would send SIGINT and leave the watchdog signal pending.
func TestForceWatchdogWhileStarting(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "booting")
	s.pid = 999999
	s.state.Store(StateStarting)
	s.forceWatchdog()
	if s.pendingStopSignal != 0 || s.stopReason == ReasonTerminated {
		t.Errorf("acted while STARTING: pending=%v reason=%v", s.pendingStopSignal, s.stopReason)
	}
}

// reload-notify follows systemd's Type=notify-reload: RELOADING=1 with a
// MONOTONIC_USEC= no older than the signal, then READY=1; a RELOADING=1
// without the timestamp, or from before the signal, does not count.
func TestReloadNotifyCycle(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	svc := NewProcessService(set, "reloader")
	rec := svc.Record()
	rec.SetReloadNotify(true)
	rec.NoteReloadSignalled()
	begin := uint64(rec.reloadBegin.Load())

	rec.handleNotify(process.ParseNotifyMessage([]byte("RELOADING=1")), nil)
	if rec.ReloadState() != "signalled" {
		t.Fatalf("RELOADING=1 without MONOTONIC_USEC counted: %s", rec.ReloadState())
	}
	rec.handleNotify(process.NotifyMessage{Reloading: true, MonotonicUSec: begin - 1}, nil)
	if rec.ReloadState() != "signalled" {
		t.Fatalf("a RELOADING=1 from before the signal counted: %s", rec.ReloadState())
	}
	rec.handleNotify(process.NotifyMessage{Reloading: true, MonotonicUSec: begin + 5}, nil)
	if rec.ReloadState() != "reloading" {
		t.Fatalf("after RELOADING=1: %s", rec.ReloadState())
	}
	rec.handleNotify(process.NotifyMessage{Ready: true}, nil)
	if rec.ReloadState() != "done" {
		t.Fatalf("after READY=1: %s", rec.ReloadState())
	}
	if !strings.Contains(RenderShow(svc), "\nReloadState=done\n") {
		t.Error("show lacks ReloadState=done")
	}

	// Both in one message: started and finished.
	rec.NoteReloadSignalled()
	rec.handleNotify(process.NotifyMessage{Reloading: true, Ready: true, MonotonicUSec: uint64(rec.reloadBegin.Load())}, nil)
	if rec.ReloadState() != "done" {
		t.Errorf("RELOADING=1 and READY=1 together: %s", rec.ReloadState())
	}
	if m := process.ParseNotifyMessage([]byte("RELOADING=1\nMONOTONIC_USEC=123")); !m.Reloading || m.MonotonicUSec != 123 {
		t.Errorf("parsed %+v", m)
	}
}

// A notify handler waiting for queueMu gives up once the listener is
// being stopped by someone holding queueMu (Stopped -> teardownNotifySocket
// waits for the listener goroutine): without that, PID 1 deadlocked.
func TestNotifyHandlerYieldsToTeardown(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "closing")
	set.queueMu.Lock()
	done := make(chan struct{})
	go func() {
		s.extendTimeout(time.Minute)
		s.resetRestartBackoff()
		s.overrideWatchdog(time.Second)
		s.forceWatchdog()
		close(done)
	}()
	time.Sleep(20 * time.Millisecond) // the handlers are waiting for the lock
	s.notifyClosing.Store(true)       // as teardownNotifySocket does before Stop
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("a notify handler kept waiting for queueMu while the listener was being stopped")
	}
	set.queueMu.Unlock()
}

// WATCHDOG=trigger right behind READY=1 is acted on once the service is
// STARTED, not dropped because the monitor has yet to hear of READY=1.
func TestWatchdogTriggerRightAfterReady(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	svc.SetReadyNotificationSD(true)
	set.AddService(svc)
	child := exec.Command("sleep", "60")
	child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	defer child.Process.Kill()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// No monitor runs: it has heard nothing until the call below.
	set.queueMu.Lock()
	svc.desired.Store(StateStarted) // else it stops by itself once up
	svc.state.Store(StateStarting)
	svc.pid = child.Process.Pid
	svc.readyPipeRead, svc.readyCh = pr, make(chan bool, 1)
	svc.setSDPipe(pw)
	set.queueMu.Unlock()

	svc.forceWatchdog() // before READY=1 it stays ignored
	if svc.watchdogAsked {
		t.Error("a trigger before READY=1 is kept")
	}
	svc.Record().handleNotify(process.NotifyMessage{Ready: true, WatchdogTrigger: true}, nil)
	svc.handleReadyNotification(true)
	if got := svc.State(); got != StateStopping {
		t.Errorf("state %v, want STOPPING by the watchdog", got)
	}
	set.queueMu.Lock()
	svc.cancelTimer()
	set.queueMu.Unlock()
}

// A start that waits for its dependencies with the process of the run before
// kept (a stop taken back) has nothing to interrupt: a WATCHDOG=trigger of
// that process is acted on, whether the monitor has heard of READY=1 or not.
func TestWatchdogTriggerOfAKeptProcessWhileTheStartWaits(t *testing.T) {
	for _, heard := range []bool{false, true} {
		set, _ := newTestSet()
		svc := NewProcessService(set, "svc")
		svc.SetReadyNotificationSD(true)
		set.AddService(svc)
		child := exec.Command("sleep", "60")
		child.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		set.queueMu.Lock()
		svc.desired.Store(StateStarted)
		svc.state.Store(StateStarting)
		svc.waitingForDeps = true
		svc.pid = child.Process.Pid
		svc.readyPipeRead, svc.readyCh = pr, make(chan bool, 1)
		svc.setSDPipe(pw)
		set.queueMu.Unlock()

		svc.forceWatchdog() // before READY=1 it stays ignored
		if st := svc.State(); st != StateStarting {
			t.Errorf("state %v by a trigger before READY=1", st)
		}
		if heard {
			svc.Record().handleNotify(process.NotifyMessage{Ready: true}, nil)
			svc.handleReadyNotification(true)
			if st := svc.State(); st != StateStarting {
				t.Errorf("state %v by READY=1, with the start waiting", st)
			}
			svc.Record().handleNotify(process.NotifyMessage{WatchdogTrigger: true}, nil)
		} else {
			svc.Record().handleNotify(process.NotifyMessage{Ready: true, WatchdogTrigger: true}, nil)
			svc.handleReadyNotification(true)
		}
		if got := svc.State(); got != StateStopping {
			t.Errorf("READY=1 heard first %v: state %v, want STOPPING by the watchdog", heard, got)
		}
		set.queueMu.Lock()
		svc.cancelTimer()
		svc.stopWatchdogWatcherLocked()
		svc.closeReadyPipe()
		set.queueMu.Unlock()
		_ = child.Process.Kill()
		_ = child.Wait()
	}
}

// EXTEND_TIMEOUT_USEC= that comes with READY=1, or after it and before the
// monitor has heard of that, is for the running service: its runtime-max
// and its watchdog.
func TestExtendTimeoutSentWithReady(t *testing.T) {
	for _, together := range []bool{false, true} {
		set, _ := newTestSet()
		svc := NewProcessService(set, "svc")
		svc.SetReadyNotificationSD(true)
		svc.SetRuntimeMax(time.Minute)
		svc.SetWatchdogTimeout(time.Minute)
		set.AddService(svc)
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		set.queueMu.Lock()
		svc.desired.Store(StateStarted) // else it stops by itself once up
		svc.state.Store(StateStarting)
		svc.readyPipeRead, svc.readyCh = pr, make(chan bool, 1)
		svc.setSDPipe(pw)
		set.queueMu.Unlock()

		if together {
			svc.Record().handleNotify(process.NotifyMessage{Ready: true, ExtendTimeout: time.Hour}, nil)
		} else {
			svc.Record().handleNotify(process.NotifyMessage{Ready: true}, nil)
			svc.Record().handleNotify(process.NotifyMessage{ExtendTimeout: time.Hour}, nil)
		}
		svc.handleReadyNotification(true)

		set.queueMu.Lock()
		if left := time.Until(svc.runtimeMaxUntil); left < 59*time.Minute {
			t.Errorf("together %v: runtime-max in %v, want an hour", together, left)
		}
		if left := time.Until(monoTime(svc.watchdogKick.Load()).Add(time.Minute)); left < 59*time.Minute {
			t.Errorf("together %v: watchdog in %v, want an hour", together, left)
		}
		svc.cancelRuntimeMaxTimer()
		svc.stopWatchdogWatcherLocked()
		svc.closeReadyPipe()
		set.queueMu.Unlock()
	}
}

// One sent before READY=1 is for the start alone.
func TestExtendTimeoutBeforeReadyIsForTheStart(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	svc.SetReadyNotificationSD(true)
	set.AddService(svc)
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	set.queueMu.Lock()
	svc.state.Store(StateStarting)
	svc.readyPipeRead, svc.readyCh = pr, make(chan bool, 1)
	svc.setSDPipe(pw)
	set.queueMu.Unlock()
	svc.Record().handleNotify(process.NotifyMessage{ExtendTimeout: time.Hour}, nil)
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	if !svc.extendOnceReady.IsZero() {
		t.Error("kept for the running service")
	}
	svc.setSDPipe(nil)
}
