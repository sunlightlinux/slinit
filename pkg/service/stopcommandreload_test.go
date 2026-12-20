package service

import (
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

// A reload while the stop-command runs is for the next run: what is left of
// this one gets the stop signal it was started with, not the new one.
func TestReloadDuringStopCommandKeepsStopSignal(t *testing.T) {
	for _, code := range []string{"0", "3"} {
		stopCommand := func(dir string) []string {
			return []string{"/bin/sh", "-c", "touch " + dir + "/stopran; " +
				"while [ ! -e " + dir + "/go ]; do sleep 0.01; done; exit " + code}
		}
		traps := func(dir string) []string {
			return []string{"HUP:touch " + dir + "/old; exit 0", "TERM:touch " + dir + "/new; exit 0"}
		}
		t.Run("process, exit "+code, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			svc := NewProcessService(set, "p")
			svc.SetCommand(trappingMain(t, dir, traps(dir)...))
			svc.SetStopCommand(stopCommand(dir))
			svc.SetStopTimeout(20 * time.Second)
			svc.SetTermSignal(syscall.SIGHUP)
			startStopTest(t, set, svc, dir)
			reloadDuringStopCommand(t, set, svc, dir)
		})
		t.Run("bgprocess, exit "+code, func(t *testing.T) {
			set, _ := newTestSet()
			dir := t.TempDir()
			svc := NewBGProcessService(set, "d")
			svc.SetCommand(trappingDaemon(t, dir, traps(dir)...))
			svc.SetStopCommand(stopCommand(dir))
			svc.SetStopTimeout(20 * time.Second)
			svc.SetTermSignal(syscall.SIGHUP)
			startBgStopTest(t, set, svc, dir)
			reloadDuringStopCommand(t, set, svc, dir)
		})
	}
}

func reloadDuringStopCommand(t *testing.T, set *ServiceSet, svc Service, dir string) {
	t.Helper()
	reload := func() {
		set.WithGraphLock(func() {
			svc.Record().SetTermSignal(syscall.SIGTERM)
			svc.Record().Flags.SignalProcessOnly = false
		})
	}
	set.StopService(svc)
	waitUntil(t, "the stop-command", func() bool { return pathExists(filepath.Join(dir, "stopran")) })
	reload()
	touch(t, filepath.Join(dir, "go"))
	// Reloads go on to the end of the stop, for the race detector.
	for end := time.Now().Add(20 * time.Second); svc.State() != StateStopped; runtime.Gosched() {
		if time.Now().After(end) {
			t.Fatalf("%v, want STOPPED", svc.State())
		}
		reload()
	}
	if pathExists(filepath.Join(dir, "new")) || !pathExists(filepath.Join(dir, "old")) {
		t.Error("the process did not get the stop signal of its own run")
	}
}
