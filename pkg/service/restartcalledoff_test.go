package service

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// eventLog keeps the events of a service. They come under queueMu.
type eventLog struct{ got []ServiceEvent }

func (l *eventLog) ServiceEvent(_ Service, e ServiceEvent) { l.got = append(l.got, e) }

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

// Whoever waits for the start to come hears that it was called off; a
// slinitctl start would wait for good.
func TestStopInRestartDelayCancelsTheStart(t *testing.T) {
	set, svc, _ := parkedRestart(t)
	var l eventLog
	svc.Record().AddListener(&l)
	set.StopService(svc)
	if !slices.Contains(l.got, EventStartCancelled) {
		t.Errorf("events of the stop = %v, want %v among them", l.got, EventStartCancelled)
	}
}

// So do the descriptors the service stored, unless
// file-descriptor-store-preserve keeps them past a stop.
func TestStopInRestartDelayEndsTheDescriptorStore(t *testing.T) {
	for preserve, want := range map[string]int{"no": 0, "yes": 1} {
		t.Run(preserve, func(t *testing.T) {
			set, svc, _ := parkedRestart(t)
			f, err := os.Open(os.DevNull)
			if err != nil {
				t.Fatal(err)
			}
			set.queueMu.Lock()
			svc.Record().SetFDStoreMax(1)
			svc.Record().SetFDStorePreserve(preserve)
			err = svc.Record().FDStore().Add(process.FDStoreEntry{Name: "kept", File: f})
			set.queueMu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			set.StopService(svc)
			if got := svc.Record().FDStore().Len(); got != want {
				t.Errorf("%d descriptors stored after the stop, want %d", got, want)
			}
		})
	}
}
