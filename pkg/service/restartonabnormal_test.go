package service

import (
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
