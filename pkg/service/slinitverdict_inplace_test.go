package service

import (
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// failedBySlinit is the verdict on ONE run ("The verdict belongs to one
// run: the next start begins clean", slinitverdict_test.go). It is only
// cleared in initiateStart and ResetFailed. A smooth recovery relaunches
// the process without leaving STARTED, so the managed-oom monitor's
// verdict on the run it killed is still set for the replacement process,
// and for every one after it. When the service finally ends on its own
// with exit code 0 (here: the restart limit stops the smooth recoveries),
// that clean exit is judged a failure: is-failed says yes and
// failure-action fires instead of success-action.
//
// The control case kills the first run with a plain SIGKILL (no verdict
// from slinit): the very same ending is then a success.
func TestVerdictDoesNotSurviveSmoothRecovery(t *testing.T) {
	for _, c := range []struct {
		name string
		oom  bool
	}{
		{"control-plain-kill", false},
		{"managed-oom-kill", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, _ := newTestSet()
			got := make(chan SystemAction, 4)
			set.OnSystemAction = func(a SystemAction, _ string, _ int) { got <- a }
			marker := filepath.Join(t.TempDir(), "second-run")
			svc := NewProcessService(set, "stale-"+c.name)
			// Run 1 stays up. Every later run finishes its work and
			// exits 0.
			svc.SetCommand([]string{"/bin/sh", "-c",
				"if [ -e " + marker + " ]; then sleep 0.2; exit 0; fi; : > " + marker + "; exec sleep 60"})
			svc.Record().SetSmoothRecovery(true)
			svc.SetRestartDelay(10 * time.Millisecond)
			svc.SetRestartLimits(30*time.Second, 2)
			svc.Record().SetFailureAction(ActionPoweroff)
			svc.Record().SetSuccessAction(ActionReboot)
			set.AddService(svc)
			set.StartService(svc)
			mustReachState(t, svc, StateStarted)
			first := waitForNewPID(set, svc, 0, 2*time.Second)
			if !waitFor(2*time.Second, func() bool { _, err := os.Stat(marker); return err == nil }) {
				t.Fatal("run 1 never got going")
			}

			if c.oom {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"),
					[]byte(strconv.Itoa(first)+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				m := &set.managedOOM
				m.manual = true
				e := &oomEntry{rec: svc.Record(), name: svc.Name(), cgPath: dir}
				m.register(set, e)
				defer m.unregister(svc.Record())
				if !m.kill(set, e, time.Now(), "test") {
					t.Fatal("the monitor did not act")
				}
			} else {
				_ = syscall.Kill(first, syscall.SIGKILL)
			}

			// Smooth recovery replaces the killed run; the service never
			// leaves STARTED. The replacements exit 0 until the restart
			// limit ends the recoveries and the service stops.
			select {
			case a := <-got:
				if a != ActionReboot {
					t.Errorf("a process that exited 0 fired action %v, want %v (success-action): "+
						"the verdict on the earlier, killed run was applied to it", a, ActionReboot)
				}
			case <-time.After(8 * time.Second):
				t.Fatalf("no action fired; state %v", svc.State())
			}
			mustReachState(t, svc, StateStopped)
			set.queueMu.Lock()
			es := svc.GetExitStatus()
			failed := svc.Record().IsFailed()
			set.queueMu.Unlock()
			if !es.Exited() || es.ExitCode() != 0 {
				t.Fatalf("test premise: last run's exit status = %+v, want exit code 0", es)
			}
			if failed {
				t.Errorf("IsFailed = true for a run that exited with code 0")
			}
		})
	}
}
