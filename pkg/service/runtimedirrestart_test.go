package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// runtime-directory-preserve = restart keeps the directory over a restart
// that was asked for (slinitctl restart: a stop that says a start follows),
// not only over an automatic one; a stop removes it.
func TestRuntimeDirectoryPreservedOverARequestedRestart(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	rt := filepath.Join(dir, "rt")
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.Record().SetServiceDirs([]process.ServiceDir{{Path: rt, Base: dir, Mode: 0o755, Volatile: true}}, 2)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	kept := filepath.Join(rt, "kept")
	if err := os.WriteFile(kept, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	set.MarkRestartingService(svc)
	set.StopService(svc)
	mustReachState(t, svc, StateStopped)
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("the stop of a restart emptied the runtime directory: %v", err)
	}
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	set.StopService(svc)
	mustReachState(t, svc, StateStopped)
	if _, err := os.Stat(rt); err == nil {
		t.Error("a stop left the runtime directory")
	}
}
