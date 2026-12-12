package service

import (
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func verdictSet(set *ServiceSet, sr *ServiceRecord) bool {
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	return sr.failedBySlinit
}

// The two bgprocess smooth-recovery launches (at once, and after the
// rest of restart-delay) and the on-demand launch begin a new run
// without a start, and end slinit's verdict on the run before, as the
// process service's recovery does
// (TestVerdictDoesNotSurviveSmoothRecovery).
//
// These read the flag itself. No end of such a service shows it
// otherwise: a bgprocess daemon's death carries no status (Vanished)
// and is a failure with or without the verdict, a recovery launcher
// that fails ends the service as failed by its own reason, one that
// overruns start-timeout is given a verdict of its own
// (TestBGRecoveryLauncherOverrunRestartsOnFailure), and an on-demand
// service ends by an operator's stop or the trigger limit, never by its
// process's exit.
func TestVerdictEndsWithBGRecoveryAndOnDemandLaunch(t *testing.T) {
	for _, c := range []struct {
		name  string
		delay time.Duration
	}{
		{"bgprocess-at-once", 10 * time.Millisecond},
		{"bgprocess-after-restart-delay", 1500 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, _ := newTestSet()
			pidFile := filepath.Join(t.TempDir(), "daemon.pid")
			svc := NewBGProcessService(set, "bg-verdict")
			svc.SetCommand(bgTestLongDaemon(pidFile))
			svc.SetPIDFile(pidFile)
			svc.SetSmoothRecovery(true)
			svc.SetRestartDelay(c.delay)
			set.AddService(svc)
			set.StartService(svc)
			mustReachState(t, svc, StateStarted)
			first := waitForDaemonPID(t, pidFile, 0, 5*time.Second)
			t.Cleanup(func() { stopBGTestService(t, set, svc, pidFile) })
			if c.delay < time.Second {
				time.Sleep(100 * time.Millisecond) // past restart-delay: relaunch at once
			}
			// What the managed-oom monitor does before it kills.
			set.queueMu.Lock()
			svc.Record().markFailedBySlinit()
			set.queueMu.Unlock()
			_ = syscall.Kill(first, syscall.SIGKILL)
			if waitForDaemonPID(t, pidFile, first, 8*time.Second) == 0 {
				t.Fatalf("no recovery (state %v)", svc.State())
			}
			if !waitFor(2*time.Second, func() bool { return !verdictSet(set, svc.Record()) }) {
				t.Errorf("the verdict on the killed run is still set for the recovered daemon")
			}
			if st := svc.State(); st != StateStarted {
				t.Errorf("state %v, want STARTED", st)
			}
		})
	}

	t.Run("on-demand", func(t *testing.T) {
		// A short directory: t.TempDir() carries this test's long
		// name, and a unix socket path has about 100 bytes.
		dir, err := os.MkdirTemp("", "od")
		if err != nil {
			t.Fatal(err)
		}
		defer os.RemoveAll(dir)
		sock := filepath.Join(dir, "s")
		set, _ := newTestSet()
		svc := newOnDemand(t, set, "od-verdict", sock, []string{"/bin/sleep", "60"})
		defer stopAndWait(t, set, svc)
		set.StartService(svc)
		mustReachState(t, svc, StateStarted)
		set.queueMu.Lock()
		svc.Record().markFailedBySlinit() // left by an earlier launch slinit killed
		set.queueMu.Unlock()
		conn, err := net.DialTimeout("unix", sock, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if waitForNewPID(set, svc, 0, 3*time.Second) == 0 {
			t.Fatal("no launch for the client")
		}
		if verdictSet(set, svc.Record()) {
			t.Errorf("the verdict on an earlier launch is still set for this one")
		}
	})
}
