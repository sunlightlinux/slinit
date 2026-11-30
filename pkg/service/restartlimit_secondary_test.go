package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// dinit ff559cb (test_secondary_proc_fail): a dependent's restart limit
// holds for the restarts its dependency's crashes cause, not only for its
// own. dep may restart without limit; app, which needs it, twice. dep's
// third crash stops app, which must not come back, and dep, which then
// nothing needs, must stop with it rather than keep looping.
func TestRestartLimitHoldsForSecondaryRestarts(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	depRuns := filepath.Join(dir, "dep")
	appRuns := filepath.Join(dir, "app")

	dep := NewProcessService(set, "dep")
	dep.SetCommand([]string{"/bin/sh", "-c", "echo x >> " + depRuns + "; sleep 0.3; exit 1"})
	dep.SetAutoRestart(RestartAlways)
	dep.SetRestartDelay(20 * time.Millisecond)
	dep.SetRestartLimits(time.Minute, 100)
	set.AddService(dep)

	app := NewProcessService(set, "app")
	app.SetCommand([]string{"/bin/sh", "-c", "echo x >> " + appRuns + "; exec sleep 60"})
	app.SetAutoRestart(RestartAlways)
	app.SetRestartDelay(20 * time.Millisecond)
	app.SetRestartLimits(time.Minute, 2)
	app.Record().AddDep(dep, DepRegular)
	set.AddService(app)
	defer set.StopService(app)
	defer set.StopService(dep)

	set.StartService(app)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && !(app.State() == StateStopped && dep.State() == StateStopped) {
		time.Sleep(20 * time.Millisecond)
	}
	count := func(p string) int {
		b, _ := os.ReadFile(p)
		return strings.Count(string(b), "x")
	}
	if a, d := app.State(), dep.State(); a != StateStopped || d != StateStopped {
		t.Fatalf("app %v, dep %v after dep's crashes used app's limit; want both STOPPED (app ran %d times, dep %d)",
			a, d, count(appRuns), count(depRuns))
	}
	time.Sleep(500 * time.Millisecond)
	if n := count(appRuns); n != 3 {
		t.Errorf("app ran %d times, want 3 (its limit of 2 restarts held for restarts dep caused)", n)
	}
	if n := count(depRuns); n != 3 {
		t.Errorf("dep ran %d times, want 3 (nothing needed it after app gave up)", n)
	}
}
