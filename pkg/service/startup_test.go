package service

import (
	"reflect"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

type cgWrite struct{ path, file, value string }

func recordStartupWrites(t *testing.T) *[]cgWrite {
	t.Helper()
	var seen []cgWrite
	old := writeStartupCgroup
	writeStartupCgroup = func(path string, s process.CgroupSetting) error {
		seen = append(seen, cgWrite{path, s.File, s.Value})
		return nil
	}
	t.Cleanup(func() { writeStartupCgroup = old })
	return &seen
}

func startupRec(t *testing.T, set *ServiceSet, name string) *ServiceRecord {
	t.Helper()
	svc := NewInternalService(set, name)
	set.AddService(svc)
	rec := svc.Record()
	rec.SetSlice("slinit")
	rec.SetCgroupSettings([]process.CgroupSetting{{File: "cpu.weight", Value: "200"}})
	rec.SetStartupCgroupSettings([]process.CgroupSetting{
		{File: "cpu.weight", Value: "50"},
		{File: "memory.high", Value: "1G"},
	})
	return rec
}

// The startup values go over the steady ones while the boot service
// has not started and again once a shutdown begins; not in between,
// and never into a cgroup the service does not own.
func TestSpawnCgroupSettingsByPhase(t *testing.T) {
	set, _ := newTestSet()
	rec := startupRec(t, set, "web")
	steady := []process.CgroupSetting{{File: "cpu.weight", Value: "200"}}
	withStartup := append(append([]process.CgroupSetting(nil), steady...), rec.startupCgroupSettings...)

	// No boot service: there is no boot to wait for.
	if got := rec.spawnCgroupSettings(); !reflect.DeepEqual(got, steady) {
		t.Errorf("no boot service: %v", got)
	}
	set.SetBootServiceName("boot")
	if got := rec.spawnCgroupSettings(); !reflect.DeepEqual(got, withStartup) {
		t.Errorf("booting: %v, want %v", got, withStartup)
	}
	set.bootDone.Store(true)
	// Booted: the steady values; memory.high, which the service sets no
	// cgroup-* value for, is not written (memory is never retuned).
	if got := rec.spawnCgroupSettings(); !reflect.DeepEqual(got, steady) {
		t.Errorf("booted: %v, want %v", got, steady)
	}
	// A weight with no cgroup-* value gets the kernel default, so its
	// controller is there for the shutdown's retune.
	rec.SetStartupCgroupSettings([]process.CgroupSetting{{File: "io.weight", Value: "10"}, {File: "memory.max", Value: "1G"}})
	want := append(append([]process.CgroupSetting(nil), steady...), process.CgroupSetting{File: "io.weight", Value: "default 100"})
	if got := rec.spawnCgroupSettings(); !reflect.DeepEqual(got, want) {
		t.Errorf("booted, io weight: %v, want %v", got, want)
	}
	rec.SetStartupCgroupSettings(withStartup[1:])
	set.restartEnabled.Store(false) // a shutdown has begun
	if got := rec.spawnCgroupSettings(); !reflect.DeepEqual(got, withStartup) {
		t.Errorf("shutting down: %v", got)
	}
	// The record's own slice is gone: the default cgroup is shared.
	rec.SetSlice("")
	if got := rec.spawnCgroupSettings(); !reflect.DeepEqual(got, steady) {
		t.Errorf("shared cgroup: %v", got)
	}
}

// When the boot service reaches STARTED, a running service with
// startup-* values gets the steady weights back: its cgroup-* value, or
// the kernel's default. Its memory values are left (they are written
// only by a start), as systemd's manager_invalidate_startup_units.
func TestBootReadyRetunesToSteady(t *testing.T) {
	seen := recordStartupWrites(t)
	set, _ := newTestSet()
	set.SetBootServiceName("boot")
	rec := startupRec(t, set, "web")
	set.StartService(rec.self)
	idle := startupRec(t, set, "idle") // not running: nothing to write
	_ = idle
	boot := NewInternalService(set, "boot")
	set.AddService(boot)
	*seen = nil
	set.StartService(boot)

	want := []cgWrite{{"/sys/fs/cgroup/slinit/web", "cpu.weight", "200"}}
	if !reflect.DeepEqual(*seen, want) {
		t.Errorf("writes at boot ready: %v, want %v", *seen, want)
	}
	// Once only: the boot service starting again is not a new boot.
	*seen = nil
	set.StopService(boot)
	set.StartService(boot)
	if len(*seen) != 0 {
		t.Errorf("a restart of the boot service retuned again: %v", *seen)
	}
}

// A shutdown puts the startup weights back on the running services, and
// never a memory value: memory.max lowered under a running service is an
// OOM kill from PID 1.
func TestShutdownRetunesToStartup(t *testing.T) {
	seen := recordStartupWrites(t)
	set, _ := newTestSet()
	rec := startupRec(t, set, "web")
	set.StartService(rec.self)
	*seen = nil
	set.StopAllServices(ShutdownPoweroff)
	want := []cgWrite{{"/sys/fs/cgroup/slinit/web", "cpu.weight", "50"}}
	if !reflect.DeepEqual(*seen, want) {
		t.Errorf("writes at shutdown: %v, want %v", *seen, want)
	}
}

// A start in the startup phase notes the weights it wrote; a reload that
// then drops the startup-* lines still gets the steady weight back when
// the boot ends.
func TestRetuneAfterReloadDropsStartup(t *testing.T) {
	seen := recordStartupWrites(t)
	set, _ := newTestSet()
	set.SetBootServiceName("boot")
	rec := startupRec(t, set, "web")
	rec.SetStartupCgroupSettings([]process.CgroupSetting{{File: "io.weight", Value: "10"}})
	rec.spawnCgroupSettings() // a start while booting
	if !reflect.DeepEqual(rec.startupWritten, []string{"io.weight"}) {
		t.Fatalf("startupWritten = %v", rec.startupWritten)
	}
	set.StartService(rec.self)
	rec.SetStartupCgroupSettings(nil) // the reload
	*seen = nil
	set.retuneStartupCgroups(false, []Service{rec.self})
	want := []cgWrite{{"/sys/fs/cgroup/slinit/web", "io.weight", "default 100"}}
	if !reflect.DeepEqual(*seen, want) {
		t.Errorf("writes: %v, want %v", *seen, want)
	}
	if rec.startupWritten != nil {
		t.Errorf("startupWritten kept: %v", rec.startupWritten)
	}
}

func TestSteadyValue(t *testing.T) {
	set, _ := newTestSet()
	rec := startupRec(t, set, "web")
	rec.SetCgroupSettings([]process.CgroupSetting{
		{File: "io.weight", Value: "300"},
		{File: "io.weight", Value: "400"},
		{File: "io.weight", Device: "/dev/sda", Value: "900"},
	})
	for file, want := range map[string]string{
		"io.weight": "400", "cpu.weight": "100", "memory.high": "max",
		"memory.low": "0", "memory.max": "max", "memory.swap.max": "max", "pids.max": "",
	} {
		if got := rec.steadyValue(file); got != want {
			t.Errorf("steadyValue(%s) = %q, want %q", file, got, want)
		}
	}
}

// Only the start of the main process gets the startup values: a
// stop-command or reload-command (ApplyProcessAttrs alone) runs while
// the main process is in the cgroup, and must not write memory.max.
func TestHooksGetPlainCgroupSettings(t *testing.T) {
	set, _ := newTestSet()
	set.SetBootServiceName("boot")
	rec := startupRec(t, set, "web")
	var hook, start process.ExecParams
	rec.ApplyProcessAttrs(&hook)
	if !reflect.DeepEqual(hook.CgroupSettings, rec.cgroupSettings) {
		t.Errorf("a hook got %v", hook.CgroupSettings)
	}
	rec.ApplyProcessAttrs(&start)
	rec.ApplyStartCgroups(&start)
	if len(start.CgroupSettings) != 3 {
		t.Errorf("a start while booting got %v", start.CgroupSettings)
	}
}

// A boot service that fails ends the boot too: the weights go back.
func TestFailedBootEndsStartup(t *testing.T) {
	seen := recordStartupWrites(t)
	set, _ := newTestSet()
	set.SetBootServiceName("boot")
	rec := startupRec(t, set, "web")
	set.StartService(rec.self)
	boot := NewInternalService(set, "boot")
	set.AddService(boot)
	*seen = nil
	boot.Record().failedToStart(true, false)
	if !set.bootDone.Load() || set.inStartupPhase() {
		t.Error("a failed boot left the startup phase on")
	}
	want := []cgWrite{{"/sys/fs/cgroup/slinit/web", "cpu.weight", "200"}}
	if !reflect.DeepEqual(*seen, want) {
		t.Errorf("writes: %v, want %v", *seen, want)
	}
}
