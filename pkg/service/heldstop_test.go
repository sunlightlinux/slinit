package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A process that dies is restarted without waiting for a dependent that is
// slow to stop. Where that waits for a cron run or the removal of cgroups,
// and a stop for good comes meanwhile, the service waits for the dependent
// after all.
func TestHeldRestartTurnedStopWaitsForTheDependent(t *testing.T) {
	oldTree, oldWhole := removeCgroupTreeFunc, removeWholeCgroupTree
	defer func() { removeCgroupTreeFunc, removeWholeCgroupTree = oldTree, oldWhole }()
	for _, hold := range []string{"cron", "cgroups"} {
		for _, stop := range []bool{false, true} {
			t.Run(map[bool]string{false: hold + ", restart", true: hold + ", stop for good"}[stop], func(t *testing.T) {
				set, _ := newTestSet()
				s := NewProcessService(set, "s")
				rec := s.Record()
				s.SetCommand([]string{"/bin/sleep", "60"})
				s.SetRestartDelay(0)
				rec.SetAutoRestart(RestartAlways)
				dir := t.TempDir()
				began, goOn := filepath.Join(dir, "began"), filepath.Join(dir, "go-on")
				held := &rec.cronHeld
				release := func() {
					if err := os.WriteFile(goOn, nil, 0o644); err != nil {
						t.Error(err)
					}
				}
				if hold == "cron" {
					s.SetCronConfig([]string{"/bin/sh", "-c",
						"echo x > " + began + "; until [ -e " + goOn + " ]; do sleep 0.02; done"}, time.Hour, 0, "")
				}
				set.AddService(s)
				d := addTestSvcs(t, set, "d")[0]
				d.autoStop = false
				d.Record().AddDep(s, DepRegular)
				set.StartService(s)
				set.StartService(d)
				mustReachState(t, s, StateStarted)
				locked := func(f func()) {
					set.queueMu.Lock()
					defer set.queueMu.Unlock()
					f()
				}
				if hold == "cron" {
					waitFile(t, began)
				} else {
					removal := make(chan struct{})
					release = func() { close(removal) }
					removeCgroupTreeFunc = func(string) error { return process.ErrCgroupsLeft }
					removeWholeCgroupTree = func(string) error { <-removal; return nil }
					held = &rec.cgroupHeld
					locked(func() { rec.SetDelegate(true, nil) })
					runsIn(rec, t.TempDir())
				}
				isHeld := func() (h bool) { locked(func() { h = *held }); return h }
				locked(func() { d.Started(); set.processQueuesLocked() })

				killIfAlive(s.PID())
				waitUntil(t, "the restart to be held", isHeld)
				if stop {
					set.StopService(s)
				}
				release()
				waitUntil(t, "the hold to end", func() bool { return !isHeld() })
				if st := d.State(); st != StateStopping {
					t.Fatalf("setup: the dependent is %v", st)
				}
				// What follows the hold is done under the same lock.
				if st := s.State(); stop && st != StateStopping {
					t.Errorf("%v with its dependent still stopping, want STOPPING", st)
				} else if !stop && st == StateStopping {
					t.Error("the restart waits for the dependent")
				}

				// The removal of the next run's cgroup is not held.
				locked(func() {
					removeCgroupTreeFunc = func(string) error { return nil }
					d.Stopped()
					set.processQueuesLocked()
				})
				if !stop {
					set.StopService(s)
				}
				mustReachState(t, s, StateStopped)
			})
		}
	}
}
