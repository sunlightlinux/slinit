package service

import (
	"errors"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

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
	oldRead := readStartupCgroup
	readStartupCgroup = func(string, string) ([]byte, error) {
		return nil, errors.New("fake cgroup: unreadable") // retune as if it held the startup value
	}
	t.Cleanup(func() { writeStartupCgroup, readStartupCgroup = old, oldRead })
	return &seen
}

// cgroupHolds makes the retune read content from every cgroup file.
func cgroupHolds(content map[string]string) {
	readStartupCgroup = func(_ string, file string) ([]byte, error) {
		if c, ok := content[file]; ok {
			return []byte(c), nil
		}
		return nil, fs.ErrNotExist
	}
}

// A weight changed since the start (slinitctl set-property writes the
// cgroup directly) is the operator's: the end of the boot leaves it,
// and retunes only a weight still at its startup value. A missing knob
// (no io controller) is skipped.
func TestBootEndKeepsASetPropertyWeight(t *testing.T) {
	seen := recordStartupWrites(t)
	set, _ := newTestSet()
	set.SetBootServiceName("boot")
	rec := startupRec(t, set, "web")
	rec.SetStartupCgroupSettings([]process.CgroupSetting{
		{File: "cpu.weight", Value: "50"}, {File: "io.weight", Value: "10"},
	})
	rec.spawnCgroupSettings()
	set.StartService(rec.self)

	for _, c := range []struct {
		name    string
		content map[string]string
		want    []cgWrite
	}{
		{"both at startup", map[string]string{"cpu.weight": "50\n", "io.weight": "default 10\n8:0 300\n"},
			[]cgWrite{{"/sys/fs/cgroup/slinit/web", "cpu.weight", "200"}, {"/sys/fs/cgroup/slinit/web", "io.weight", "default 100"}}},
		{"cpu set-property", map[string]string{"cpu.weight": "700\n", "io.weight": "default 10\n"},
			[]cgWrite{{"/sys/fs/cgroup/slinit/web", "io.weight", "default 100"}}},
		{"io set-property, no cpu", map[string]string{"io.weight": "default 900\n"}, nil},
	} {
		rec.spawnCgroupSettings()
		cgroupHolds(c.content)
		*seen = nil
		set.retuneStartupCgroups(false, []Service{rec.self})
		if !reflect.DeepEqual(*seen, c.want) {
			t.Errorf("%s: writes %v, want %v", c.name, *seen, c.want)
		}
	}
	// A shutdown puts the startup weight back over a set-property one.
	cgroupHolds(map[string]string{"cpu.weight": "700\n", "io.weight": "default 900\n"})
	*seen = nil
	set.retuneStartupCgroups(true, []Service{rec.self})
	if len(*seen) != 2 {
		t.Errorf("shutdown writes %v, want both startup weights", *seen)
	}
}

func TestHoldsValue(t *testing.T) {
	for _, c := range []struct {
		content, file, value string
		want                 bool
	}{
		{"50\n", "cpu.weight", "50", true},
		{"500\n", "cpu.weight", "50", false},
		{"default 10\n8:0 300\n", "io.weight", "10", true},
		{"default 10\n", "io.weight", "default 10", true},
		{"8:0 10\ndefault 100\n", "io.weight", "10", false},
		{"", "cpu.weight", "50", false},
		{"0-3,5\n", "cpuset.cpus", "0-3,5", true},
		{"0-3\n", "cpuset.cpus", "0-3,5", false},
		{"\n", "cpuset.mems", "0", false},
	} {
		if got := holdsValue([]byte(c.content), c.file, c.value); got != c.want {
			t.Errorf("holdsValue(%q, %s, %s) = %v", c.content, c.file, c.value, got)
		}
	}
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
	if !reflect.DeepEqual(rec.startupWritten, []process.CgroupSetting{{File: "io.weight", Value: "10"}}) {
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

// A startup cpuset with no cgroup-cpuset-cpus gives way to the parent's
// CPUs when the boot ends: the empty set, or, where the kernel refuses
// that under a populated cgroup (ENOSPC, measured on 6.12), every
// possible CPU. cpuset.mems is not retuned (a migration PID 1 would
// wait for), and a cpuset partition keeps its startup CPUs.
func TestBootEndLiftsAStartupCpuset(t *testing.T) {
	seen := recordStartupWrites(t)
	writeStartupCgroup = func(path string, s process.CgroupSetting) error {
		*seen = append(*seen, cgWrite{path, s.File, s.Value})
		if s.Value == "\n" {
			return fmt.Errorf("write %s: %w", s.File, syscall.ENOSPC)
		}
		return nil
	}
	oldPossible := possibleCPUSet
	possibleCPUSet = func(file string) string { return map[string]string{"cpuset.cpus": "0-7"}[file] }
	t.Cleanup(func() { possibleCPUSet = oldPossible })

	set, _ := newTestSet()
	set.SetBootServiceName("boot")
	svc := NewInternalService(set, "web")
	set.AddService(svc)
	rec := svc.Record()
	rec.SetSlice("slinit")
	rec.SetStartupCgroupSettings([]process.CgroupSetting{{File: "cpuset.cpus", Value: "0"}, {File: "cpuset.mems", Value: "0"}})
	rec.spawnCgroupSettings()
	set.StartService(svc)
	cgroupHolds(map[string]string{"cpuset.cpus": "0\n", "cpuset.mems": "0\n"})
	*seen = nil
	set.retuneStartupCgroups(false, []Service{svc})
	cg := "/sys/fs/cgroup/slinit/web"
	want := []cgWrite{{cg, "cpuset.cpus", "\n"}, {cg, "cpuset.cpus", "0-7"}}
	if !reflect.DeepEqual(*seen, want) {
		t.Errorf("writes %q, want %q", *seen, want)
	}

	rec.SetCgroupSettings([]process.CgroupSetting{{File: "cpuset.cpus.partition", Value: "root"}})
	rec.spawnCgroupSettings()
	*seen = nil
	set.retuneStartupCgroups(false, []Service{svc})
	if len(*seen) != 0 {
		t.Errorf("a partition's cpuset was retuned: %q", *seen)
	}
}

// A boot service that waits for one with manual = yes, as enabling a
// service only a timer starts makes it do, is never STARTED: what waits
// for the end of the boot runs all the same, after a while.
func TestWhenBootedStalledBoot(t *testing.T) {
	old := bootWaitMax.Load()
	defer bootWaitMax.Store(old)
	set, _ := newTestSet()
	log := &bootLogger{}
	set.logger = log
	set.SetBootServiceName("boot")
	boot := NewInternalService(set, "boot")
	set.AddService(boot)
	job := sleeper(set, "job")
	job.Record().SetManualStart(true)
	boot.Record().AddDep(job, DepWaitsFor)
	set.StartService(boot)
	defer set.StopService(boot)
	bootWaitMax.Store(10 * time.Millisecond)
	ran := make(chan struct{}, 2)
	for range 2 {
		set.WhenBooted(func() { ran <- struct{}{} })
	}
	for range 2 {
		select {
		case <-ran:
		case <-time.After(10 * time.Second):
			t.Fatal("what waited for the end of the boot never ran")
		}
	}
	if st := boot.State(); st != StateStarting {
		t.Errorf("boot %v, want still STARTING: the case this test is for is gone", st)
	}
	if n := log.count("The boot is not over after 10ms"); n != 1 {
		t.Errorf("said %d times that the boot goes on, want once", n)
	}

	// AfterBoot has no limit: it waits for a boot that does end.
	after := make(chan struct{})
	set.AfterBoot(func() { close(after) })
	select {
	case <-after:
		t.Fatal("AfterBoot ran before the end of the boot")
	default:
	}
	set.StartService(job)
	for range 2 { // held until the end of the boot, then at once
		select {
		case <-after:
		case <-time.After(20 * time.Second):
			t.Fatal("AfterBoot never ran")
		}
		after = make(chan struct{})
		again := after
		set.AfterBoot(func() { close(again) })
	}
}

// bootLogger keeps what is logged at info level.
type bootLogger struct {
	testLogger
	mu   sync.Mutex
	said []string
}

func (l *bootLogger) Info(format string, args ...interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.said = append(l.said, fmt.Sprintf(format, args...))
}

func (l *bootLogger) count(prefix string) (n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.said {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

// CPUWeight=idle with a StartupCPUWeight=: the weight holds during the boot,
// cpu.idle from then on, and no start after it writes a weight that the
// kernel refuses or that would end cpu.idle.
func TestStartupWeightAndIdle(t *testing.T) {
	seen := recordStartupWrites(t)
	set, _ := newTestSet()
	set.SetBootServiceName("boot")
	rec := startupRec(t, set, "web")
	idle, weight := process.CgroupSetting{File: "cpu.idle", Value: "1"}, process.CgroupSetting{File: "cpu.weight", Value: "50"}
	rec.SetCgroupSettings([]process.CgroupSetting{idle})
	rec.SetStartupCgroupSettings([]process.CgroupSetting{weight})
	if got := rec.spawnCgroupSettings(); !reflect.DeepEqual(got, []process.CgroupSetting{idle, weight}) {
		t.Errorf("booting: %v", got)
	}
	set.StartService(rec.self)
	*seen = nil
	set.retuneStartupCgroups(false, []Service{rec.self})
	if want := []cgWrite{{"/sys/fs/cgroup/slinit/web", "cpu.idle", "1"}}; !reflect.DeepEqual(*seen, want) {
		t.Errorf("boot over: %v, want %v", *seen, want)
	}
	set.bootDone.Store(true)
	if got := rec.spawnCgroupSettings(); !reflect.DeepEqual(got, []process.CgroupSetting{idle}) {
		t.Errorf("booted: %v", got)
	}
}
