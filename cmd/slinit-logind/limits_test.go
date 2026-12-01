package main

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/process"
)

func limitProp(name string, v any) Property { return Property{Name: name, Value: dbus.MakeVariant(v)} }

// What pam_slinit.so sends, as pam_systemd sends it, and what it must
// write into the session's scope. The expected values are spelled out:
// they are the kernel's file formats, not something to recompute.
func TestSessionLimitsWrittenAsTheKernelTakesThem(t *testing.T) {
	cases := []struct {
		name  string
		props []Property
		want  []process.CgroupSetting
	}{
		{"none", nil, nil},
		{"memory", []Property{limitProp("MemoryMax", uint64(1<<30))},
			[]process.CgroupSetting{{File: "memory.max", Value: "1073741824"}}},
		{"tasks", []Property{limitProp("TasksMax", uint64(200))},
			[]process.CgroupSetting{{File: "pids.max", Value: "200"}}},
		{"cpu weight", []Property{limitProp("CPUWeight", uint64(50))},
			[]process.CgroupSetting{{File: "cpu.weight", Value: "50"}}},
		// systemd's "idle" is weight 0: cpu.idle=1, cpu.weight untouched.
		{"cpu idle", []Property{limitProp("CPUWeight", uint64(0))},
			[]process.CgroupSetting{{File: "cpu.idle", Value: "1"}}},
		{"io weight", []Property{limitProp("IOWeight", uint64(500))},
			[]process.CgroupSetting{{File: "io.weight", Value: "default 500"}}},
		// Infinity is what a new cgroup has: nothing to write, so no
		// controller is needed for it either.
		{"infinity", []Property{
			limitProp("MemoryMax", uint64(math.MaxUint64)),
			limitProp("TasksMax", uint64(math.MaxUint64)),
			limitProp("RuntimeMaxUSec", uint64(math.MaxUint64)),
		}, nil},
		// A runtime limit is a timer, not a cgroup file.
		{"runtime only", []Property{limitProp("RuntimeMaxUSec", uint64(3600e6))}, nil},
		{"last one wins", []Property{
			limitProp("TasksMax", uint64(10)),
			limitProp("TasksMax", uint64(math.MaxUint64)),
			limitProp("IOWeight", uint64(10)),
			limitProp("IOWeight", uint64(20)),
		}, []process.CgroupSetting{{File: "io.weight", Value: "default 20"}}},
		{"all", []Property{
			limitProp("MemoryMax", uint64(4096)),
			limitProp("TasksMax", uint64(1)),
			limitProp("CPUWeight", uint64(10000)),
			limitProp("IOWeight", uint64(1)),
		}, []process.CgroupSetting{
			{File: "memory.max", Value: "4096"},
			{File: "pids.max", Value: "1"},
			{File: "cpu.weight", Value: "10000"},
			{File: "io.weight", Value: "default 1"},
		}},
	}
	for _, c := range cases {
		l, err := parseSessionLimits(c.props)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := l.cgroupSettings(); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: writes %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSessionLimitsRuntimeMax(t *testing.T) {
	l, err := parseSessionLimits([]Property{limitProp("RuntimeMaxUSec", uint64(90e6))})
	if err != nil || l.RuntimeMaxUSec == nil || *l.RuntimeMaxUSec != 90e6 {
		t.Fatalf("RuntimeMaxUSec 90s: %+v, %v", l, err)
	}
	// 0 is accepted, as PID 1 accepts it for a scope: it ends at once.
	l, err = parseSessionLimits([]Property{limitProp("RuntimeMaxUSec", uint64(0))})
	if err != nil || l.RuntimeMaxUSec == nil || *l.RuntimeMaxUSec != 0 {
		t.Fatalf("RuntimeMaxUSec 0: %+v, %v", l, err)
	}
	if runtimeDeadline(math.MaxUint64-5, 10) != math.MaxUint64 {
		t.Error("a deadline past the end of the clock wrapped around")
	}
}

// MemoryMaxScale is a share of RAM scaled to UINT32_MAX (pam_systemd's
// "50%"), turned into bytes at a page boundary.
func TestSessionLimitsMemoryMaxScale(t *testing.T) {
	const mem = 8 << 30
	orig := physicalMemory
	physicalMemory = func() (uint64, error) { return mem, nil }
	t.Cleanup(func() { physicalMemory = orig })
	page := uint64(os.Getpagesize())

	l, err := parseSessionLimits([]Property{limitProp("MemoryMaxScale", uint32(math.MaxUint32))})
	if err != nil || l.MemoryMax != mem {
		t.Fatalf("100%%: %d, %v; want %d", l.MemoryMax, err, uint64(mem))
	}
	l, err = parseSessionLimits([]Property{limitProp("MemoryMaxScale", uint32(math.MaxUint32/4))})
	if err != nil {
		t.Fatal(err)
	}
	if l.MemoryMax > mem/4 || l.MemoryMax < mem/4-page || l.MemoryMax%page != 0 {
		t.Errorf("25%% of %d is %d: not within a page below a quarter", uint64(mem), l.MemoryMax)
	}
}

// Anything slinit-logind would not enforce is refused, before anything
// is made; pam_slinit.so then opens the session without the properties.
func TestSessionLimitsRefused(t *testing.T) {
	orig := physicalMemory
	physicalMemory = func() (uint64, error) { return 8 << 30, nil }
	t.Cleanup(func() { physicalMemory = orig })
	cases := []struct {
		name  string
		props []Property
	}{
		{"unknown name", []Property{limitProp("OOMPolicy", "continue")}},
		{"unknown after a good one", []Property{limitProp("TasksMax", uint64(5)), limitProp("MemoryHigh", uint64(5))}},
		{"MemoryMax as u", []Property{limitProp("MemoryMax", uint32(5))}},
		{"MemoryMaxScale as t", []Property{limitProp("MemoryMaxScale", uint64(5))}},
		{"CPUWeight as s", []Property{limitProp("CPUWeight", "idle")}},
		{"MemoryMax 0", []Property{limitProp("MemoryMax", uint64(0))}},
		{"MemoryMaxScale 0", []Property{limitProp("MemoryMaxScale", uint32(0))}},
		{"TasksMax 0", []Property{limitProp("TasksMax", uint64(0))}},
		{"CPUWeight past max", []Property{limitProp("CPUWeight", uint64(10001))}},
		{"IOWeight 0", []Property{limitProp("IOWeight", uint64(0))}},
		{"IOWeight past max", []Property{limitProp("IOWeight", uint64(10001))}},
	}
	for _, c := range cases {
		_, err := parseSessionLimits(c.props)
		if err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
			t.Errorf("%s: %v, want InvalidArgs", c.name, err)
		}
	}
}

func TestCreateSessionRefusesBadPropertiesBeforeMakingAnything(t *testing.T) {
	m := usersBus(t)
	_, _, _, _, _, _, _, _, err := m.CreateSession(root, 1000, 4242, "login", "tty", "user", "", "", 0, "", "", false, "", "",
		[]Property{limitProp("TasksMax", uint64(0))})
	if err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
		t.Fatalf("CreateSession: %v, want InvalidArgs", err)
	}
	if fileExists(filepath.Join(stateRoot, "next-session-id")) {
		t.Error("a refused CreateSession used up a session id")
	}
	if got, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*")); len(got) != 1 {
		t.Errorf("sessions after a refusal: %v, want only c1", got)
	}
}

// A limit the kernel will not take is reported, and the others are
// still written: as systemd's set_attribute_and_warn, not all or nothing.
func TestApplySessionLimitsOneFailureKeepsTheOthers(t *testing.T) {
	scope := filepath.Join(t.TempDir(), "c7")
	if err := os.Mkdir(scope, 0o755); err != nil {
		t.Fatal(err)
	}
	orig := writeCgroupSettings
	t.Cleanup(func() { writeCgroupSettings = orig })
	var written []string
	writeCgroupSettings = func(_ string, s []process.CgroupSetting) error {
		if s[0].File == "memory.max" {
			return errors.New("no memory controller")
		}
		written = append(written, s[0].File)
		return nil
	}
	w := uint64(300)
	failed := applySessionLimits(scope, sessionLimits{MemoryMax: 1 << 30, TasksMax: 50, IOWeight: 300, CPUWeight: &w})
	if len(failed) != 1 || !strings.Contains(failed[0].Error(), "memory") {
		t.Errorf("failures %v, want the memory one alone", failed)
	}
	if strings.Join(written, " ") != "pids.max cpu.weight io.weight" {
		t.Errorf("written %v, want pids.max cpu.weight io.weight", written)
	}
	// io.bfq.weight, scaled as systemd's BFQ_WEIGHT: 300 is 100 + 200*900/9900.
	_ = os.Chmod(filepath.Join(scope, "io.bfq.weight"), 0o600) // written 0200, as a cgroup file
	if b, err := os.ReadFile(filepath.Join(scope, "io.bfq.weight")); err != nil || string(b) != "118" {
		t.Errorf("io.bfq.weight = %q (%v), want 118", b, err)
	}
	if !fileExists(scope) {
		t.Error("the scope went with a limit that did not hold")
	}
}

func TestApplySessionLimitsWithoutLimitsWritesNothing(t *testing.T) {
	orig := writeCgroupSettings
	t.Cleanup(func() { writeCgroupSettings = orig })
	called := false
	writeCgroupSettings = func(string, []process.CgroupSetting) error { called = true; return errors.New("x") }
	// RuntimeMaxUSec alone is a timer; no controller is involved.
	five := uint64(5)
	if err := applySessionLimits("/nonexistent", sessionLimits{RuntimeMaxUSec: &five}); len(err) != 0 || called {
		t.Errorf("applySessionLimits with no cgroup limit: err=%v, wrote=%v", err, called)
	}
}

// RuntimeMaxUSec ends the session when it runs out, as PID 1 stops a
// scope whose RuntimeMaxSec= has passed.
// waitRuntimeMax returns a function that waits until the runtime limit of
// session id has been enforced to the end, so that the test's cleanup
// does not restore stateRoot under the timer's goroutine.
func waitRuntimeMax(t *testing.T, id string) func() bool {
	t.Helper()
	done := make(chan struct{}, 1)
	orig := runtimeMaxDone
	runtimeMaxDone = func(got string) {
		if got == id {
			done <- struct{}{}
		}
	}
	t.Cleanup(func() { runtimeMaxDone = orig })
	return func() bool {
		select {
		case <-done:
			return true
		case <-time.After(3 * time.Second):
			return false
		}
	}
}

func TestRuntimeMaxTerminatesTheSession(t *testing.T) {
	m := usersBus(t)
	wait := waitRuntimeMax(t, "c1")
	m.armRuntimeMax("c1", monotonicUSec()+20e3)
	if !wait() || fileExists(sessionFile("c1")) {
		t.Fatal("session c1 outlived its runtime limit")
	}
}

// A session that ends first takes its timer with it: a later session
// under the same id (or none) must not be terminated by it.
func TestRuntimeMaxDisarmedWhenTheSessionEnds(t *testing.T) {
	m := usersBus(t)
	m.armRuntimeMax("c1", monotonicUSec()+100e3)
	if err := m.releaseSession("c1"); err != nil {
		t.Fatal(err)
	}
	withSession(t, "c1", 1000)
	time.Sleep(300 * time.Millisecond)
	if !fileExists(sessionFile("c1")) {
		t.Fatal("a released session's runtime timer still fired")
	}
	m.runtimeMu.Lock()
	n := len(m.runtimeTimers)
	m.runtimeMu.Unlock()
	if n != 0 {
		t.Errorf("%d runtime timers left after the session ended", n)
	}
}

// A slinit-logind restarted within the boot arms the limit again from
// the record; one that ran out meanwhile ends the session at once.
func TestRuntimeMaxReArmedFromTheRecord(t *testing.T) {
	m := usersBus(t)
	rec := SessionRecord{ID: "c2", UserID: 1000, LeaderPID: uint32(os.Getpid()),
		Limits: &sessionLimits{RuntimeDeadline: monotonicUSec()}}
	if err := writeJSONAtomic(sessionFile("c2"), rec); err != nil {
		t.Fatal(err)
	}
	wait := waitRuntimeMax(t, "c2")
	m.reapDeadSessions()
	t.Cleanup(func() { m.stopLeaderWatch("c1") })
	if !wait() || fileExists(sessionFile("c2")) {
		t.Fatal("an expired runtime limit was not enforced after a restart")
	}
	if !fileExists(sessionFile("c1")) {
		t.Error("a session without a runtime limit was ended")
	}
}

// PID 0 asks for the caller; a caller whose pid the bus cannot give gets
// no session, as systemd-logind refuses it, rather than one with no
// leader that nothing would ever end.
func TestCreateSessionRefusesAnUnknownCallerPID(t *testing.T) {
	m := usersBus(t)
	before, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*"))
	_, _, _, _, _, _, _, _, err := m.CreateSession(root, 1000, 0, "login", "tty", "user", "", "", 0, "", "", false, "", "", nil)
	if err == nil || err.Name != "org.freedesktop.DBus.Error.Failed" {
		t.Fatalf("CreateSession with an unknown caller pid: %v, want Failed", err)
	}
	if after, _ := filepath.Glob(filepath.Join(stateRoot, "sessions", "*")); len(after) != len(before) {
		t.Errorf("sessions %v, before %v", after, before)
	}
}
