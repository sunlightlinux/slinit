package service

import (
	"os"
	"syscall"
	"testing"
	"time"
)

// bgEventually waits up to ten seconds for ok.
func bgEventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// bgStopDuringRecovery brings svc to a stop whose stop-command runs while
// the launcher of a smooth recovery does. The launcher goes on with then
// once dir/go is there (by default it forks a
// daemon again), the stop-command ends once dir/end is.
func bgStopDuringRecovery(t *testing.T, then string) (*ServiceSet, *BGProcessService, string) {
	t.Helper()
	set, _ := newTestSet()
	dir := t.TempDir()
	svc := NewBGProcessService(set, "d")
	first := trappingDaemon(t, dir, "TERM:touch "+dir+"/termed; exit 0")[2]
	if then == "" {
		then = first
	}
	svc.SetCommand([]string{"/bin/sh", "-c", "if [ ! -e " + dir + "/once ]; then touch " + dir + "/once; " + first + "; fi\n" +
		"rm -f " + dir + "/d.pid; touch " + dir + "/relaunched; while [ ! -e " + dir + "/go ]; do sleep 0.02; done\n" + then})
	svc.SetStopCommand([]string{"/bin/sh", "-c", "touch " + dir + "/stopran; while [ ! -e " + dir + "/end ]; do sleep 0.02; done"})
	svc.SetStopTimeout(30 * time.Second)
	svc.SetSmoothRecovery(true)
	svc.SetRestartDelay(0)
	pid := startBgStopTest(t, set, svc, dir)
	t.Cleanup(func() { // whatever fails: let both go, then the last daemon
		bgTouch(t, dir+"/go")
		bgTouch(t, dir+"/end")
		killIfAlive(lockedDaemonPID(set, svc))
	})
	syscall.Kill(pid, syscall.SIGKILL)
	bgEventually(t, "no smooth recovery", func() bool { return pathExists(dir + "/relaunched") })
	set.StopService(svc)
	bgEventually(t, "the stop-command never ran", func() bool { return pathExists(dir + "/stopran") })
	bgTouch(t, dir+"/go")
	bgEventually(t, "the launcher did not end", func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return svc.launcherPID == 0
	})
	return set, svc, dir
}

func bgTouch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Error(err)
	}
}

// The launcher of a smooth recovery ends, leaving its daemon, while the
// stop-command of a stop begun meanwhile runs: the daemon is signalled
// when the command ends. It was not, and the stop had no timer left.
func TestBGStopCommandOutlivesRecoveryLauncher(t *testing.T) {
	set, svc, dir := bgStopDuringRecovery(t, "")
	bgEventually(t, "the new daemon was not found", func() bool { return lockedDaemonPID(set, svc) > 0 })
	bgTouch(t, dir+"/end")
	if got := waitState(t, svc, StateStopped, 5*time.Second); got != StateStopped {
		t.Fatalf("state %v, want STOPPED", got)
	}
	if !pathExists(dir + "/termed") {
		t.Error("the new daemon was not sent SIGTERM")
	}
}

// The same with a launcher that fails: the service is STOPPED only once
// its stop-command has ended.
func TestBGStopWaitsForStopCommandAfterFailedRecovery(t *testing.T) {
	_, svc, dir := bgStopDuringRecovery(t, "exit 1")
	if got := svc.State(); got != StateStopping {
		t.Errorf("state %v with the stop-command running, want STOPPING", got)
	}
	bgTouch(t, dir+"/end")
	mustReachState(t, svc, StateStopped)
}
