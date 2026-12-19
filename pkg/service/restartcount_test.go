package service

import (
	"syscall"
	"testing"
)

// A start asked for while the service stops follows the stop, and is no
// automatic restart: show's NRestarts does not count it. The restart after
// a crash it does.
func TestRestartCountLeavesOutRequestedStarts(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	svc := NewProcessService(set, "p")
	svc.SetCommand(trappingMain(t, dir, "TERM:sleep 0.3; exit 0"))
	svc.Record().SetAutoRestart(RestartAlways)
	main := startStopTest(t, set, svc, dir)

	set.StopService(svc)
	mustReachState(t, svc, StateStopping)
	set.StartService(svc)
	next := func(old int) (pid int) {
		t.Helper()
		waitUntil(t, "the next run", func() bool {
			pid = svc.PID()
			return pid > 0 && pid != old && svc.State() == StateStarted
		})
		return pid
	}
	second := next(main)
	if n := svc.Record().RestartCount(); n != 0 {
		t.Errorf("RestartCount = %d after a stop and a start, want 0", n)
	}
	if err := syscall.Kill(second, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	next(second)
	if n := svc.Record().RestartCount(); n != 1 {
		t.Errorf("RestartCount = %d after a crash, want 1", n)
	}
}
