package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// parkedRestart is a service with a runtime directory kept over a restart,
// waiting out its restart-delay.
func parkedRestart(t *testing.T) (set *ServiceSet, svc *ProcessService, runtimeDir string) {
	t.Helper()
	set, _ = newTestSet()
	dir := t.TempDir()
	runtimeDir = filepath.Join(dir, "rt")
	svc = NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.SetRestartDelay(time.Hour)
	svc.Record().SetAutoRestart(RestartAlways)
	svc.Record().SetServiceDirs([]process.ServiceDir{{Path: runtimeDir, Base: dir, Mode: 0o755, Volatile: true}}, 2)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	killIfAlive(svc.PID())
	waitUntil(t, "the restart-delay", func() bool { return set.RestartPending(svc) })
	if _, err := os.Stat(runtimeDir); err != nil {
		t.Fatalf("the runtime directory is not kept for the restart: %v", err)
	}
	return set, svc, runtimeDir
}

// A stop during the restart-delay is the end of the service: what was kept
// for the restart (runtime-directory-preserve = restart) goes.
func TestStopInRestartDelayRemovesTheRuntimeDirectory(t *testing.T) {
	set, svc, runtimeDir := parkedRestart(t)
	set.StopService(svc)
	if _, err := os.Stat(runtimeDir); err == nil {
		t.Error("the stop left the runtime directory")
	}
}
