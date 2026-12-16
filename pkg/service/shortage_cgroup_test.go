package service

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A cgroup.events that cannot be read does not say the cgroup is empty:
// exit-type = cgroup went to STOPPED with the workload still running.
func TestCgroupDrainThatCannotBeRead(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	events := filepath.Join(dir, "cgroup.events")
	if err := os.Symlink(events, events); err != nil { // ELOOP, also for root
		t.Fatal(err)
	}
	svc := NewProcessService(set, "p")
	svc.SetCommand(trappingMain(t, dir))
	svc.SetExitType(ExitTypeCgroup)
	log := &recordingLogger{}
	set.logger = log
	startStopTest(t, set, svc, dir)
	set.queueMu.Lock()
	svc.Record().SetCgroupPath(dir)
	set.queueMu.Unlock()
	set.StopService(svc)
	// The main process is gone; only the cgroup decides from here on.
	waitUntil(t, "the main process's end", func() bool {
		return log.count("waiting for cgroup drain") == 1 || svc.State() == StateStopped
	})
	if st := svc.State(); st != StateStopping {
		t.Fatalf("state = %v with the cgroup unreadable, want STOPPING", st)
	}
	tmp := filepath.Join(dir, "new")
	if err := os.WriteFile(tmp, []byte("populated 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, events); err != nil {
		t.Fatal(err)
	}
	if got := waitState(t, svc, StateStopped, 20*time.Second); got != StateStopped {
		t.Errorf("state = %v after the cgroup drained, want STOPPED", got)
	}
}

// Likewise the wait itself, which looked once more and ended.
func TestCgroupDrainReadFailsWhileWaiting(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	dir := t.TempDir()
	events := filepath.Join(dir, "cgroup.events")
	if err := os.Symlink(events, events); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		svc.waitCgroupThenDispatch(dir, StateStopped, process.ChildExit{})
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("the drain ended on a failed read")
	case <-time.After(3 * cgroupDrainPollInterval):
	}
	os.Remove(events) // the cgroup is gone
	<-done
}

// An OOM count that could not be read when the service started is not
// zero: a kill from an earlier run stopped the new one.
func TestOOMBaselineThatCannotBeRead(t *testing.T) {
	restore := setOOMPollIntervalForTesting(5 * time.Millisecond)
	defer restore()
	set, _ := newTestSet()
	svc := NewInternalService(set, "oom")
	set.AddService(svc)
	dir := t.TempDir()
	events := filepath.Join(dir, "memory.events")
	if err := os.Symlink(events, events); err != nil {
		t.Fatal(err)
	}
	if _, err := readOOMCounters(events); err == nil {
		t.Fatal("setup: the read did not fail")
	}
	svc.Record().SetCgroupPath(dir)
	svc.Record().SetOOMPolicy(OOMStop)
	set.StartService(svc)

	replace := func(kills uint64) {
		tmp := filepath.Join(dir, "new")
		writeMemoryEvents(t, tmp, kills, 0)
		if err := os.Rename(tmp, events); err != nil {
			t.Fatal(err)
		}
	}
	replace(1)
	time.Sleep(100 * time.Millisecond) // twenty polls
	if st := svc.State(); st != StateStarted {
		t.Fatalf("state = %v after an old kill was first seen, want STARTED", st)
	}
	kills := uint64(1)
	waitUntil(t, "a new kill to stop the service", func() bool {
		kills++ // the first may be what the watcher takes as its baseline
		replace(kills)
		return svc.State() == StateStopped
	})
}
