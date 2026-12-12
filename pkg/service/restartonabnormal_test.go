package service

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// slinit-systemd-convert writes systemd's Restart=on-abnormal and
// on-abort as restart = on-failure with every exit code 1-255 in
// normal-exit: no restart after an exit code, as systemd does not
// restart them after one, and a restart after an unclean signal, as it
// does. These two tests are the runtime half that mapping relies on.

func allExitCodes() []int {
	codes := make([]int, 0, 255)
	for c := 1; c <= 255; c++ {
		codes = append(codes, c)
	}
	return codes
}

func TestOnAbnormalMappingNoRestartAfterExitCode(t *testing.T) {
	set, svc, counter := runCountingService(t, "abn-code", "sleep 0.05; exit 3", RestartOnFailure)
	svc.Record().SetNormalExitCodes(allExitCodes())
	set.StartService(svc)
	mustReachState(t, svc, StateStopped)
	time.Sleep(300 * time.Millisecond)
	if n := runCount(t, counter); n != 1 {
		t.Errorf("ran %d times, want 1: an exit code is not abnormal", n)
	}
	if !svc.Record().IsFailed() {
		t.Error("exit 3 is no longer a failure; normal-exit should only stop the restart")
	}
}

func TestOnAbnormalMappingRestartAfterSignal(t *testing.T) {
	set, svc, counter := runCountingService(t, "abn-sig", "sleep 0.05; kill -SEGV $$", RestartOnFailure)
	svc.Record().SetNormalExitCodes(allExitCodes())
	set.StartService(svc)
	defer set.StopService(svc)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && runCount(t, counter) < 2 {
		time.Sleep(25 * time.Millisecond)
	}
	if n := runCount(t, counter); n < 2 {
		t.Errorf("ran %d time(s), want a restart after SIGSEGV", n)
	}
}

// A Type=forking daemon (bgprocess) is not slinit's child, so when it
// goes there is no exit status, only Vanished, which on-failure takes
// for a failure: it is restarted after an exit code too, normal-exit or
// not. The converter must not claim otherwise for Type=forking.
func TestOnAbnormalMappingForkingRestartsAfterExitCode(t *testing.T) {
	set, _ := newTestSet()
	pidFile := filepath.Join(t.TempDir(), "daemon.pid")
	svc := NewBGProcessService(set, "abn-forking")
	// The daemon exits 3 a moment after the launcher has reported it.
	svc.SetCommand([]string{"/bin/sh", "-c", "(sleep 0.3; exit 3) & echo $! > " + pidFile + "; exit 0"})
	svc.SetPIDFile(pidFile)
	svc.SetAutoRestart(RestartOnFailure)
	svc.Record().SetNormalExitCodes(allExitCodes())
	set.AddService(svc)
	set.StartService(svc)
	if got := waitForState(t, svc, StateStarted, 5*time.Second); got != StateStarted {
		t.Fatalf("expected STARTED, got %v", got)
	}
	first := waitForDaemonPID(t, pidFile, 0, 5*time.Second)
	if first == 0 {
		t.Fatal("no daemon pid in the pidfile")
	}
	t.Cleanup(func() { stopBGTestService(t, set, svc, pidFile) })
	if second := waitForDaemonPID(t, pidFile, first, 10*time.Second); second == 0 {
		t.Errorf("the daemon that exited 3 was not restarted (state %v): normal-exit now reaches a "+
			"Type=forking daemon, and the converter's note for it is wrong", svc.State())
	}
}

// Restart=on-watchdog: on-failure with every exit code and signal in
// normal-exit. A crash, a signal included, is not restarted; the
// watchdog's expiry is, as its restart is decided where it fires and
// normal-exit does not gate it.
func TestOnWatchdogMappingRestartsOnlyAfterTheWatchdog(t *testing.T) {
	allSignals := []syscall.Signal{syscall.SIGSEGV, syscall.SIGABRT, syscall.SIGKILL, syscall.SIGTERM, syscall.SIGUSR1}
	set, svc, counter := runCountingService(t, "wd-crash", "sleep 0.05; kill -SEGV $$", RestartOnFailure)
	svc.Record().SetNormalExitCodes(allExitCodes())
	svc.Record().SetNormalExitSignals(allSignals)
	set.StartService(svc)
	mustReachState(t, svc, StateStopped)
	time.Sleep(300 * time.Millisecond)
	if n := runCount(t, counter); n != 1 {
		t.Errorf("a SIGSEGV crash ran it %d times, want 1: only the watchdog restarts", n)
	}

	// A real watchdog: armed once the process says it is ready.
	set, svc, counter = runCountingService(t, "wd-fire", "echo r >&3; exec sleep 30", RestartOnFailure)
	svc.SetReadyNotification(3, "")
	svc.SetWatchdogTimeout(300 * time.Millisecond)
	svc.SetStartTimeout(2 * time.Second)
	svc.Record().SetNormalExitCodes(allExitCodes())
	svc.Record().SetNormalExitSignals(allSignals)
	set.StartService(svc)
	defer set.StopService(svc)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && runCount(t, counter) < 2 {
		time.Sleep(25 * time.Millisecond)
	}
	if n := runCount(t, counter); n < 2 {
		t.Errorf("ran %d time(s), want a restart after the watchdog fired", n)
	}
}
