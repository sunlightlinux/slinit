package service

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The stop of a frozen service thaws it first, and only then signals it;
// one that is not frozen is left alone.
func TestStopThawsAFrozenService(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "web")
	set.AddService(svc)
	dir := t.TempDir()
	svc.Record().SetCgroupPath(dir)
	file := filepath.Join(dir, "cgroup.freeze")
	state := func() string { data, _ := os.ReadFile(file); return string(data) }

	for _, freeze := range []string{"slinitctl", "somebody else", ""} {
		set.StartService(svc)
		want := ""
		if freeze == "somebody else" {
			if err := os.WriteFile(file, []byte("1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			want = "0"
		}
		if freeze == "slinitctl" {
			if err := svc.Record().Freeze(); err != nil {
				t.Fatal(err)
			}
			if state() != "1" {
				t.Fatalf("cgroup.freeze = %q after a freeze", state())
			}
			want = "0"
		}
		shown := "running"
		if freeze != "" {
			shown = "frozen"
		}
		if _, kv := showKV(t, svc); kv["FreezerState"] != shown {
			t.Errorf("frozen by %q: FreezerState=%q, want %q", freeze, kv["FreezerState"], shown)
		}
		set.StopService(svc)
		if svc.State() != StateStopped {
			t.Fatalf("state %v, want STOPPED", svc.State())
		}
		if state() != want {
			t.Errorf("frozen by %q: cgroup.freeze = %q after the stop, want %q", freeze, state(), want)
		}
		os.Remove(file)
	}
}

// A freeze waits for the scheduling lock, which a start holds from its look
// at the cgroup to the end of its fork.
func TestFreezeHoldsTheSchedulingLock(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "web")
	set.AddService(svc)
	dir := t.TempDir()
	svc.Record().SetCgroupPath(dir)
	// A FIFO nobody reads yet: the freeze stops in its write.
	file := filepath.Join(dir, "cgroup.freeze")
	if err := syscall.Mkfifo(file, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- svc.Record().Freeze() }()
	defer func() {
		f, err := os.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	waitUntil(t, "the freeze to hold the scheduling lock", func() bool {
		if set.queueMu.TryLock() {
			set.queueMu.Unlock()
			return false
		}
		return true
	})
}

// A service that is stopping is not frozen: the stop thaws as it begins,
// and frozen after that it would wait for the stop-timeout's kill.
func TestAStoppingServiceIsNotFrozen(t *testing.T) {
	set, _ := newTestSet()
	dir := t.TempDir()
	svc := NewProcessService(set, "p")
	svc.SetCommand(trappingMain(t, dir, "TERM:"))
	startStopTest(t, set, svc, dir)
	cg := t.TempDir()
	runsIn(svc.Record(), cg)
	set.StopService(svc)
	mustReachState(t, svc, StateStopping)
	if err := svc.Record().Freeze(); err == nil {
		t.Error("a stopping service was frozen")
	}
	if b, err := os.ReadFile(filepath.Join(cg, "cgroup.freeze")); err == nil {
		t.Errorf("cgroup.freeze = %q", b)
	}
	if svc.Record().frozen.Load() {
		t.Error("it counts as frozen")
	}
}
