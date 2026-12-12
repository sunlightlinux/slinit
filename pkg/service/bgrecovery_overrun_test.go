package service

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A bgprocess smooth recovery whose launcher overruns start-timeout has
// failed: slinit says "start timeout exceeded during smooth recovery"
// and brings the service down with its own SIGTERM. restart =
// on-failure then read the status the launcher left in answer to that
// signal, an administrative one that "is not a failure", and did not
// restart the service: it stayed down, failed (is-failed and
// failure-action, which read the end differently, both said so). The
// same overrun at a start restarts, and so does a process service whose
// recovery timed out (handleRecoveryFailureLocked).
func TestBGRecoveryLauncherOverrunRestartsOnFailure(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "daemon.pid")
	runs := filepath.Join(dir, "runs")
	svc := NewBGProcessService(set, "bg-overrun")
	// Launcher 2, the recovery's, hangs and forks nothing. The others
	// fork the daemon and exit.
	svc.SetCommand([]string{"/bin/sh", "-c",
		"echo x >> " + runs + "; if [ $(wc -l < " + runs + ") -eq 2 ]; then exec sleep 60; fi; " +
			"sleep 300 & echo $! > " + pidFile + "; exit 0"})
	svc.SetPIDFile(pidFile)
	svc.SetSmoothRecovery(true)
	svc.SetAutoRestart(RestartOnFailure)
	svc.SetRestartDelay(10 * time.Millisecond)
	svc.SetStartTimeout(500 * time.Millisecond)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	first := waitForDaemonPID(t, pidFile, 0, 5*time.Second)
	if first == 0 {
		t.Fatal("no daemon")
	}
	t.Cleanup(func() { stopBGTestService(t, set, svc, pidFile) })
	_ = os.Remove(pidFile)
	_ = syscall.Kill(first, syscall.SIGKILL)

	// The recovery launcher hangs past start-timeout and is brought
	// down; on-failure starts the service again (launcher 3).
	if !waitFor(6*time.Second, func() bool {
		b, _ := os.ReadFile(runs)
		return len(b) >= 6 && svc.State() == StateStarted
	}) {
		b, _ := os.ReadFile(runs)
		set.queueMu.Lock()
		es, failed := svc.GetExitStatus(), svc.Record().IsFailed()
		set.queueMu.Unlock()
		t.Errorf("restart = on-failure did not restart after a smooth recovery that timed out: "+
			"state %v, %d launcher run(s), IsFailed %v, exit status %+v", svc.State(), len(b)/2, failed, es)
	}
}
