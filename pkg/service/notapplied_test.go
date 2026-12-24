package service

import (
	"path/filepath"
	"testing"
	"time"
)

// What a service starts without is logged once however often it restarts,
// and again when somebody asks for a start or a restart.
func TestNotAppliedLoggedOnce(t *testing.T) {
	set, _ := newTestSet()
	log := &recordingLogger{}
	set.logger = log
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.Record().SetTTYPath(filepath.Join(t.TempDir(), "no-tty"))
	svc.Record().SetAutoRestart(RestartAlways)
	svc.SetRestartDelay(time.Millisecond)
	svc.SetRestartLimits(time.Hour, 100)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	t.Cleanup(func() {
		set.StopService(svc)
		waitState(t, svc, StateStopped, 20*time.Second)
	})
	logged := func(want int, when string) {
		t.Helper()
		if n := log.count("tty-path cannot be used"); n != want {
			t.Fatalf("%s: logged %d times, want %d", when, n, want)
		}
	}
	up := func(n uint64) {
		t.Helper()
		waitUntil(t, "the restart", func() bool {
			return svc.Record().RestartCount() == n && svc.State() == StateStarted && svc.PID() > 0
		})
	}
	logged(1, "first start")
	for i := uint64(1); i <= 3; i++ {
		killIfAlive(svc.PID())
		up(i)
	}
	logged(1, "after three automatic restarts")

	set.queueMu.Lock()
	for m := range svc.Record().notApplied {
		svc.Record().notApplied[m] = time.Now().Add(-notAppliedRepeat)
	}
	set.queueMu.Unlock()
	killIfAlive(svc.PID())
	up(4)
	logged(2, "an hour later")

	gen, ok := set.RestartService(svc)
	if !ok {
		t.Fatal("restart refused")
	}
	waitUntil(t, "the asked restart", func() bool {
		return svc.Record().startGen.Load() > gen && svc.State() == StateStarted
	})
	logged(3, "after a restart that was asked for")

	set.StopService(svc)
	waitState(t, svc, StateStopped, 20*time.Second)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	logged(4, "after a start that was asked for")
}
