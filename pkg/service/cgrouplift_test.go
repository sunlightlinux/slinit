package service

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A start lifts what an earlier one wrote into a cgroup that is still
// there and the service no longer sets, and nothing else.
func TestStartLiftsDroppedCgroupValues(t *testing.T) {
	type cs = process.CgroupSetting
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	set.AddService(svc)
	rec := svc.Record()
	rec.SetCgroupPath(t.TempDir())
	start := func() []cs {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		var p process.ExecParams
		rec.ApplyStartCgroups(&p)
		return p.CgroupSettings
	}
	want := func(what string, got, want []cs) {
		t.Helper()
		if len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("%s: wrote %v, want %v", what, got, want)
		}
	}

	all := []cs{
		{File: "memory.max", Value: "100M"},
		{File: "pids.max", Value: "10"},
		{File: "cpu.idle", Value: "1"},
		{File: "hugetlb.2MB.max", Value: "8M"},
		{File: "io.max", Device: "/dev/sda", Value: "rbps=10"},
		{File: "io.max", Device: "/dev/sda", Value: "wbps=10"},
		{File: "io.weight", Device: "/dev/sda", Value: "50"},
		{File: "some.file", Value: "7"},
	}
	rec.SetCgroupSettings(all)
	want("the first start", start(), all)
	want("a start with the same values", start(), all)

	kept := []cs{{File: "cpu.weight", Value: "50"}, {File: "io.max", Device: "/dev/sda", Value: "wbps=20"}}
	rec.SetCgroupSettings(kept)
	want("a start after a reload", start(), append([]cs{
		{File: "memory.max", Value: "max"},
		{File: "pids.max", Value: "max"},
		{File: "cpu.idle", Value: "0"},
		{File: "hugetlb.2MB.max", Value: "max"},
		{File: "io.max", Device: "/dev/sda", Value: "rbps=max"},
		{File: "io.weight", Device: "/dev/sda", Value: "default"},
	}, kept...))
	want("the start after that", start(), kept)

	// Another record of the same service, after a reload changed its type.
	other := NewProcessService(set, "p2").Record()
	other.CarryFilterState(rec)
	other.SetCgroupPath(rec.cgroupPath)
	if got := other.withLiftedCgroups(nil); len(got) != 2 {
		t.Errorf("a new record lifts %v, want cpu.weight and io.max", got)
	}

	// Another cgroup, or one that was removed, has the defaults.
	rec.SetCgroupPath(t.TempDir())
	rec.SetCgroupSettings(nil)
	want("a start in another cgroup", start(), nil)
	rec.SetCgroupSettings(kept)
	start()
	rec.SetCgroupPath("/nonexistent/cgroup")
	start()
	rec.SetCgroupSettings(nil)
	want("a start with the cgroup gone", start(), nil)
}

// A start that fails before it has written the cgroup (a lock-file already
// held) leaves the dropped limit there: the next start lifts it.
func TestFailedStartLeavesTheLiftToTheNext(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	set.AddService(svc)
	rec := svc.Record()
	rec.SetCgroupPath(t.TempDir())
	start := func() []process.CgroupSetting {
		var p process.ExecParams
		rec.ApplyStartCgroups(&p)
		return p.CgroupSettings
	}
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	rec.SetCgroupSettings([]process.CgroupSetting{{File: "memory.max", Value: "100M"}})
	start()
	rec.SetCgroupSettings(nil)
	want := []process.CgroupSetting{{File: "memory.max", Value: "max"}}
	for _, run := range []string{"the start that fails", "the next", "the one after two failures"} {
		if got := start(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s writes %v, want %v", run, got, want)
		}
		if run != "the one after two failures" {
			noteStartExecFailure(rec, errors.New("lock-file already locked"))
		}
	}
	if got := start(); len(got) != 0 {
		t.Errorf("after a start that succeeded: writes %v, want nothing", got)
	}
}

// A startup-* value that only a start writes does not outlive the boot in a
// cgroup that does.
func TestStartupMemoryMaxIsLiftedAfterBoot(t *testing.T) {
	set, _ := newTestSet()
	set.bootServiceName = "boot"
	svc := NewProcessService(set, "p")
	set.AddService(svc)
	rec := svc.Record()
	rec.SetCgroupPath(t.TempDir())
	rec.SetStartupCgroupSettings([]process.CgroupSetting{{File: "memory.max", Value: "100M"}})
	var p process.ExecParams
	rec.ApplyStartCgroups(&p)
	if len(p.CgroupSettings) != 1 || p.CgroupSettings[0].Value != "100M" {
		t.Fatalf("during the boot: %v", p.CgroupSettings)
	}
	set.bootDone.Store(true)
	rec.ApplyStartCgroups(&p)
	if len(p.CgroupSettings) != 1 || p.CgroupSettings[0].Value != "max" {
		t.Errorf("after the boot: %v, want memory.max = max", p.CgroupSettings)
	}
}

// A failed start of a service that has no cgroup for now was to lift
// nothing: what the start before it lifted is done with, and a value
// written there since, an administrator's, is left alone.
func TestFailedStartWithNoCgroupKeepsNoLift(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	set.AddService(svc)
	rec := svc.Record()
	cg := t.TempDir()
	start := func() []process.CgroupSetting {
		var p process.ExecParams
		rec.ApplyStartCgroups(&p)
		return p.CgroupSettings
	}
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	rec.SetCgroupPath(cg)
	rec.SetCgroupSettings([]process.CgroupSetting{{File: "memory.max", Value: "100M"}})
	start()
	rec.SetCgroupSettings(nil)
	if got := start(); len(got) != 1 {
		t.Fatalf("setup: writes %v, want the lift", got)
	}
	rec.SetCgroupPath("")
	start()
	noteStartExecFailure(rec, errors.New("lock-file already locked"))
	rec.SetCgroupPath(cg)
	if got := start(); len(got) != 0 {
		t.Errorf("writes %v, want nothing", got)
	}
}
