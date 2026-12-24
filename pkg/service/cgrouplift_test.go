package service

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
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
		return cgroupStart(rec)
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
	start := func() []process.CgroupSetting { return cgroupStart(rec) }
	fails := func() []process.CgroupSetting {
		var p process.ExecParams
		rec.ApplyStartCgroups(&p)
		noteStartExecFailure(rec, errors.New("lock-file already locked"))
		return p.CgroupSettings
	}
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	rec.SetCgroupSettings([]process.CgroupSetting{{File: "memory.max", Value: "100M"}})
	start()
	rec.SetCgroupSettings(nil)
	want := []process.CgroupSetting{{File: "memory.max", Value: "max"}}
	for i, start := range []func() []process.CgroupSetting{fails, fails, start} {
		if got := start(); !reflect.DeepEqual(got, want) {
			t.Errorf("after %d failed starts: writes %v, want %v", i, got, want)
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
	if got := cgroupStart(rec); len(got) != 1 || got[0].Value != "100M" {
		t.Fatalf("during the boot: %v", got)
	}
	set.bootDone.Store(true)
	if got := cgroupStart(rec); len(got) != 1 || got[0].Value != "max" {
		t.Errorf("after the boot: %v, want memory.max = max", got)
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
	start := func() []process.CgroupSetting { return cgroupStart(rec) }
	fails := func() []process.CgroupSetting {
		var p process.ExecParams
		rec.ApplyStartCgroups(&p)
		noteStartExecFailure(rec, errors.New("lock-file already locked"))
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
	fails()
	rec.SetCgroupPath(cg)
	if got := start(); len(got) != 0 {
		t.Errorf("writes %v, want nothing", got)
	}
}

// cgroupStart is a start that comes to write the cgroup, and what it writes.
func cgroupStart(rec *ServiceRecord) []process.CgroupSetting {
	var p process.ExecParams
	rec.ApplyStartCgroups(&p)
	if p.CgroupWriting != nil {
		p.CgroupWriting()
	}
	return p.CgroupSettings
}

// A start whose launch fails for real notes what it wrote: nothing when a
// lock-file held stops it first, so a value an administrator puts there
// since is not lifted as slinit's; all of it when the fork fails, so a lift
// it made is not made again over such a value.
func TestFailedLaunchNotesWhatItWrote(t *testing.T) {
	limit := []process.CgroupSetting{{File: "memory.max", Value: "100M"}}
	for _, locked := range []bool{true, false} {
		set, _ := newTestSet()
		svc := NewProcessService(set, "p")
		set.AddService(svc)
		rec := svc.Record()
		rec.SetCgroupPath(t.TempDir())
		set.queueMu.Lock()
		if locked {
			lock := filepath.Join(t.TempDir(), "lock")
			f, err := os.Create(lock)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
			svc.SetLockFile(lock)
			svc.SetCommand([]string{"/bin/true"})
			rec.SetCgroupSettings(limit)
		} else {
			rec.SetCgroupSettings(limit)
			cgroupStart(rec)
			rec.SetCgroupSettings(nil) // to be lifted
			svc.SetCommand([]string{"/nonexistent/command"})
		}
		if err := svc.startProcess(); err == nil {
			t.Fatal("the launch did not fail")
		}
		rec.SetCgroupSettings(nil)
		if got := cgroupStart(rec); len(got) != 0 {
			t.Errorf("lock held %v: the next start writes %v, want nothing", locked, got)
		}
		set.queueMu.Unlock()
	}
}

// A limit that moved from one service to another of the same cgroup is the
// other's: the start of the first leaves it, where the other has written it
// since, or puts it back.
func TestLiftLeavesTheLimitOfAnotherServiceInTheCgroup(t *testing.T) {
	for _, tc := range []struct {
		up, otherLast bool
		want          string // "" for no write
	}{{true, true, ""}, {true, false, "200M"}, {false, true, "max"}, {false, false, "max"}} {
		set, _ := newTestSet()
		a, b := NewProcessService(set, "a"), NewProcessService(set, "b")
		set.AddService(a)
		set.AddService(b)
		cg := t.TempDir()
		set.queueMu.Lock()
		a.Record().SetCgroupPath(cg)
		b.Record().SetCgroupPath(cg)
		a.Record().SetCgroupSettings([]process.CgroupSetting{{File: "memory.max", Value: "100M"}})
		b.Record().SetCgroupSettings([]process.CgroupSetting{{File: "memory.max", Value: "200M"}})
		if tc.otherLast {
			cgroupStart(a.Record())
			cgroupStart(b.Record())
		} else {
			cgroupStart(b.Record())
			cgroupStart(a.Record())
		}
		if tc.up {
			b.state.Store(StateStarted)
		}
		a.Record().SetCgroupSettings(nil)
		got := ""
		if w := cgroupStart(a.Record()); len(w) > 0 {
			got = w[0].Value
		}
		if got != tc.want {
			t.Errorf("%+v: writes memory.max = %q", tc, got)
		}
		set.queueMu.Unlock()
	}
}

// What is put back for the other service is its value of now, not the
// startup-* one it was started with during the boot.
func TestLiftPutsBackARetunedValue(t *testing.T) {
	set, _ := newTestSet()
	a, b := NewProcessService(set, "a"), NewProcessService(set, "b")
	set.AddService(a)
	set.AddService(b)
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	set.bootServiceName = "boot"
	cg := t.TempDir()
	a.Record().SetCgroupPath(cg)
	b.Record().SetCgroupPath(cg)
	b.Record().SetStartupCgroupSettings([]process.CgroupSetting{{File: "cpu.weight", Value: "1000"}})
	cgroupStart(b.Record())
	b.state.Store(StateStarted)
	a.Record().SetCgroupSettings([]process.CgroupSetting{{File: "cpu.weight", Value: "50"}})
	cgroupStart(a.Record())
	if err := os.WriteFile(filepath.Join(cg, "cpu.weight"), []byte("50\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set.bootDone.Store(true)
	set.retuneStartupCgroups(false, []Service{b})
	a.Record().SetCgroupSettings(nil)
	if got := cgroupStart(a.Record()); len(got) != 1 || got[0].Value != "100" {
		t.Errorf("writes %v, want cpu.weight = 100", got)
	}
}

// A stop- or reload-command writes no cgroup values into the cgroup of the
// run: it undid slinitctl set-property. One whose cgroup is gone, or that no
// start wrote, gets the limits.
func TestControlCommandLeavesTheCgroupValues(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	set.AddService(svc)
	rec := svc.Record()
	cg := filepath.Join(t.TempDir(), "cg")
	if err := os.Mkdir(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	rec.SetCgroupPath(cg)
	limit := []process.CgroupSetting{{File: "memory.max", Value: "100M"}}
	rec.SetCgroupSettings(limit)
	control := func() []process.CgroupSetting {
		var p process.ExecParams
		rec.ApplyProcessAttrs(&p)
		return p.CgroupSettings
	}
	if got := control(); len(got) != 1 {
		t.Errorf("no start wrote the cgroup: a command writes %v, want %v", got, limit)
	}
	if got := cgroupStart(rec); len(got) != 1 {
		t.Fatalf("the start writes %v, want %v", got, limit)
	}
	if got := control(); len(got) != 1 {
		t.Errorf("no run: a command writes %v, want %v", got, limit)
	}
	rec.enterCgroup()
	if got := control(); len(got) != 0 {
		t.Errorf("a command writes %v into the running service's cgroup", got)
	}
	if got := cgroupStart(rec); len(got) != 1 {
		t.Errorf("the next start writes %v, want %v", got, limit)
	}
	if err := os.Remove(cg); err != nil {
		t.Fatal(err)
	}
	if got := control(); len(got) != 1 {
		t.Errorf("the cgroup is gone: a command writes %v, want %v", got, limit)
	}
}

// A cgroup two services name: the stop of one removes it while the other, a
// scripted one, is started without a process, and its next start makes it
// again, without the other's values. A command of that one writes them.
func TestControlCommandLimitsASharedCgroupMadeAgain(t *testing.T) {
	set, _ := newTestSet()
	cg := filepath.Join(t.TempDir(), "cg")
	limit := []process.CgroupSetting{{File: "memory.max", Value: "100M"}}
	old := removeCgroupFunc
	removeCgroupFunc = os.Remove
	defer func() { removeCgroupFunc = old }()
	start := func(rec *ServiceRecord) {
		t.Helper()
		if err := os.MkdirAll(cg, 0o755); err != nil {
			t.Fatal(err)
		}
		rec.enterCgroup()
		cgroupStart(rec)
	}
	a, b := NewScriptedService(set, "a"), NewProcessService(set, "b")
	for _, s := range []Service{a, b} {
		set.AddService(s)
		s.Record().SetCgroupPath(cg)
	}
	a.Record().SetCgroupSettings(limit)
	start(a.Record())
	start(b.Record())
	var p process.ExecParams
	a.Record().ApplyProcessAttrs(&p)
	if len(p.CgroupSettings) != 0 {
		t.Fatalf("setup: a command writes %v into the cgroup of the run", p.CgroupSettings)
	}
	set.queueMu.Lock()
	b.Record().removeOwnCgroup()
	set.queueMu.Unlock()
	if _, err := os.Stat(cg); err == nil {
		t.Fatal("setup: the cgroup was not removed")
	}
	start(b.Record())
	p = process.ExecParams{}
	a.Record().ApplyProcessAttrs(&p)
	if len(p.CgroupSettings) != 1 {
		t.Errorf("a command of a writes %v into the cgroup made again without its limit, want %v", p.CgroupSettings, limit)
	}
}
