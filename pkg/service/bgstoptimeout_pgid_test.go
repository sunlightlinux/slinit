package service

import (
	"syscall"
	"testing"
	"time"
)

// A daemon that ignores SIGTERM is SIGKILLed at the stop-timeout even when
// it does not lead a process group of its own: one backgrounded by a shell
// launcher without setsid stays in the launcher's group. The escalation
// used to signal the group numbered after the daemon's pid, which then does
// not exist, so the kill went nowhere and the service stayed STOPPING for
// good. dinit's kill_pg looks the group up with getpgid.
func TestBGProcessStopTimeoutKillsNonLeaderDaemon(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	svc := NewBGProcessService(set, "d")
	svc.SetCommand(trappingDaemon(t, dir, "TERM:", "INT:"))
	svc.SetStopTimeout(400 * time.Millisecond)
	daemon := startBgStopTest(t, set, svc, dir)
	if pgid, err := syscall.Getpgid(daemon); err != nil || pgid == daemon {
		t.Fatalf("daemon %d leads its own group (pgid %d, %v); the case needs one that does not", daemon, pgid, err)
	}

	stopWithin(t, set, svc, 5*time.Second)
	if processAlive(daemon) {
		t.Errorf("daemon %d survived the stop-timeout", daemon)
	}
}

// A hung stop-command and a daemon that ignores SIGTERM: the stop-timeout
// SIGKILLs both and the service reaches STOPPED.
func TestBgStopCommandHangsStopTimeoutKillsAll(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	svc := NewBGProcessService(set, "d")
	svc.SetCommand(trappingDaemon(t, dir, "TERM:", "INT:"))
	svc.SetStopCommand([]string{"/bin/sh", "-c",
		"echo $$ > " + dir + "/stop.pid; exec sleep 60"})
	svc.SetStopTimeout(400 * time.Millisecond)
	daemon := startBgStopTest(t, set, svc, dir)

	stopWithin(t, set, svc, 5*time.Second)
	stopPID := waitPIDFile(t, dir+"/stop.pid")
	defer killIfAlive(stopPID)
	if processAlive(daemon) {
		t.Errorf("daemon %d survived the stop-timeout", daemon)
	}
	if processAlive(stopPID) {
		t.Errorf("stop-command %d survived the stop-timeout", stopPID)
	}
}

// At its stop-timeout a bgprocess daemon gets what the service says, as a
// process does: survive-final-kill-signal, final-kill-signal and the abort
// settings were accepted and ignored, and it was SIGKILLed.
func TestBGProcessStopTimeoutSettings(t *testing.T) {
	for _, tc := range []struct {
		name, sig string
		set       func(*BGProcessService)
	}{
		{"final-kill-signal", "HUP", func(s *BGProcessService) { s.Record().SetFinalKillSignal(syscall.SIGHUP) }},
		{"timeout-abort-sec", "ABRT", func(s *BGProcessService) { s.SetTimeoutAbortSec(30 * time.Second) }},
		{"abort mode", "ABRT", func(s *BGProcessService) {
			s.SetStopTimeout(3 * time.Second)
			s.Record().SetTimeoutStopFailureMode(TimeoutFailureAbort)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			svc := NewBGProcessService(set, "d")
			svc.SetCommand(trappingDaemon(t, dir, "TERM:", "INT:", tc.sig+":sleep 0.2; touch "+dir+"/done; exit 0"))
			svc.SetStopTimeout(300 * time.Millisecond)
			tc.set(svc)
			startBgStopTest(t, set, svc, dir)
			stopWithin(t, set, svc, 20*time.Second)
			if !pathExists(dir + "/done") {
				t.Errorf("the daemon was killed without SIG%s, or before it was done with it", tc.sig)
			}
		})
	}
}

// One that the SIGABRT does not end is killed after timeout-abort-sec.
func TestBGProcessAbortStillKills(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	svc := NewBGProcessService(set, "d")
	// The shell takes SIGABRT once its sleep, which the signal to the
	// group dumps core of, has ended: give the trap seconds, not a moment,
	// before the SIGKILL. A builtin, so that it forks nothing.
	svc.SetCommand(trappingDaemon(t, dir, "TERM:", "INT:", "ABRT:: >"+dir+"/aborted"))
	svc.SetStopTimeout(300 * time.Millisecond)
	svc.SetTimeoutAbortSec(3 * time.Second)
	daemon := startBgStopTest(t, set, svc, dir)
	stopWithin(t, set, svc, 20*time.Second)
	if !pathExists(dir+"/aborted") || processAlive(daemon) {
		t.Errorf("SIGABRT seen: %v, daemon alive: %v", pathExists(dir+"/aborted"), processAlive(daemon))
	}
}

// survive-final-kill-signal (SendSIGKILL=no): the daemon is left to end in
// its own time, and the service is STOPPING meanwhile.
func TestBGProcessSurvivesStopTimeout(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	svc := NewBGProcessService(set, "d")
	svc.SetCommand(trappingDaemon(t, dir, "TERM:", "INT:", "USR1:touch "+dir+"/ended; exit 0"))
	svc.SetStopTimeout(100 * time.Millisecond)
	svc.Record().SetSurviveFinalKillSignal(true)
	daemon := startBgStopTest(t, set, svc, dir)
	set.StopService(svc)
	timedOut := func() bool {
		set.queueMu.RLock()
		defer set.queueMu.RUnlock()
		return svc.stopIssued && svc.timerPurpose == bgTimerNone
	}
	for end := time.Now().Add(20 * time.Second); !timedOut() && svc.State() != StateStopped; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the stop-timeout never ran out")
		}
	}
	if st := svc.State(); st != StateStopping {
		t.Errorf("state %v after the stop-timeout, want STOPPING", st)
	}
	if err := syscall.Kill(daemon, syscall.SIGUSR1); err != nil {
		t.Errorf("the daemon was killed: %v", err)
	}
	mustReachState(t, svc, StateStopped)
	if !pathExists(dir + "/ended") {
		t.Error("the daemon did not end by itself")
	}
}

// timeout-start-failure-mode picks the signal for a launcher that overran
// its start-timeout; it was always SIGINT.
func TestBGProcessStartFailureMode(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	svc := NewBGProcessService(set, "d")
	svc.SetCommand(trappingMain(t, dir, "TERM:", "INT:exit 1", "ABRT:touch "+dir+"/aborted; exit 1"))
	svc.SetPIDFile(dir + "/none.pid")
	svc.SetStartTimeout(time.Second)
	svc.SetTimeoutStartFailureMode(TimeoutFailureAbort)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStopped)
	if !pathExists(dir + "/aborted") {
		t.Error("the launcher got no SIGABRT")
	}
}
