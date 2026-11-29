package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSleepConfigParse(t *testing.T) {
	c := defaultSleepConfig()
	if !c.allowHybrid() || !c.allowSTH() || c.HibernateDelay != 2*time.Hour {
		t.Fatalf("defaults %+v", c)
	}
	c.parse("[Sleep]\nAllowHibernation=no\nSuspendState=freeze\nHibernateDelaySec=45min\n", "t")
	if c.AllowHibernation || !c.AllowSuspend {
		t.Errorf("allow: %+v", c)
	}
	// Hybrid and suspend-then-hibernate follow hibernation unless set.
	if c.allowHybrid() || c.allowSTH() {
		t.Error("hybrid/STH allowed with hibernation off")
	}
	if c.HibernateDelay != 45*time.Minute || len(c.SuspendState) != 1 || c.SuspendState[0] != "freeze" {
		t.Errorf("parsed %+v", c)
	}
	// An explicit yes does not override hibernation being off: the
	// operation is made of a hibernation.
	c.parse("[Sleep]\nAllowSuspendThenHibernate=yes\n", "t")
	if c.allowSTH() {
		t.Error("AllowSuspendThenHibernate=yes with AllowHibernation=no allowed it")
	}
	c = defaultSleepConfig()
	c.parse("[Sleep]\nAllowHybridSleep=no\n", "t")
	if c.allowHybrid() || !c.allowSTH() {
		t.Error("AllowHybridSleep=no not honoured, or leaked into suspend-then-hibernate")
	}
}

// Disallowed in sleep.conf: Can* says "na", the call is refused before
// anything is announced or asked of PID 1.
func TestSleepDisallowedByConfig(t *testing.T) {
	log := stubSlinitctl(t, 0)
	fixedCapability(t, "yes")
	c := defaultSleepConfig()
	c.AllowHibernation = false
	m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &c}
	for _, method := range []string{"Hibernate", "HybridSleep", "SuspendThenHibernate"} {
		if got := m.sleepCapability(method); got != "na" {
			t.Errorf("%s capability %q, want na", method, got)
		}
	}
	if got := m.sleepCapability("Suspend"); got != "yes" {
		t.Errorf("Suspend capability %q", got)
	}
	err := m.sleep(sleepVerb{method: "Hibernate", state: "disk"})
	if err == nil || err.Name != "org.freedesktop.login1.SleepVerbNotSupported" {
		t.Errorf("Hibernate: %v", err)
	}
	if readArgs(log) != "" || m.preparingForSleepNow() {
		t.Error("a disallowed sleep reached PID 1 or was announced")
	}
}

func TestHybridSleepAsksForHybrid(t *testing.T) {
	log := stubSlinitctl(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}
	if err := m.sleep(sleepVerb{method: "HybridSleep", state: "hybrid"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(readArgs(log)); !strings.HasSuffix(got, "suspend --no-coordination hybrid") {
		t.Errorf("PID 1 asked %q, want the hybrid state", got)
	}
}

// fakeAlarm stands in for the wake alarm: firing says whether it expired.
func fakeAlarm(t *testing.T, firing bool) *bool {
	t.Helper()
	released := new(bool)
	prev := armWakeAlarm
	armWakeAlarm = func(d time.Duration) (func() bool, func(), error) {
		return func() bool { return firing }, func() { *released = true }, nil
	}
	t.Cleanup(func() { armWakeAlarm = prev })
	return released
}

// Woken by the alarm: hibernate. Woken by the user before it: stay up.
func TestSuspendThenHibernate(t *testing.T) {
	for _, c := range []struct {
		fired     bool
		hibernate bool
	}{{true, true}, {false, false}} {
		log := stubSlinitctl(t, 0)
		released := fakeAlarm(t, c.fired)
		cfg := defaultSleepConfig()
		cfg.HibernateDelay = 30 * time.Minute
		cfg.SuspendState = []string{"nosuchstate"} // falls back to mem
		m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &cfg}

		if err := m.sleep(sleepVerb{method: "SuspendThenHibernate", state: sthState}); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(readArgs(log)), "\n")
		if !strings.HasSuffix(lines[0], " mem") {
			t.Errorf("first sleep %q, want mem", lines[0])
		}
		hibernated := len(lines) == 2 && strings.HasSuffix(lines[1], " disk")
		if hibernated != c.hibernate {
			t.Errorf("alarm fired %v: PID 1 asked %q, hibernate want %v", c.fired, lines, c.hibernate)
		}
		if !*released {
			t.Error("the wake alarm was not released")
		}
		if m.preparingForSleepNow() {
			t.Error("still announced as preparing after the sleep")
		}
	}
}

// MemorySleepMode= and HibernateMode= are written before the sleep that
// uses them, the first the kernel takes; none taken fails the sleep
// before it reaches PID 1.
func TestSleepModes(t *testing.T) {
	log := stubSlinitctl(t, 0)
	dir := t.TempDir()
	mem, disk := filepath.Join(dir, "mem_sleep"), filepath.Join(dir, "disk")
	pm, pd := memSleepPath, powerDiskPath
	memSleepPath, powerDiskPath = mem, disk
	t.Cleanup(func() { memSleepPath, powerDiskPath = pm, pd })
	os.WriteFile(mem, nil, 0o644)
	os.WriteFile(disk, nil, 0o644)

	cfg := defaultSleepConfig()
	cfg.MemorySleepMode = []string{"deep"}
	cfg.HibernateMode = []string{"shutdown"}
	m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &cfg}
	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(mem); string(b) != "deep" {
		t.Errorf("mem_sleep = %q, want deep", b)
	}
	if err := m.sleep(sleepVerb{method: "Hibernate", state: "disk"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(disk); string(b) != "shutdown" {
		t.Errorf("disk = %q, want shutdown", b)
	}

	before := readArgs(log)
	memSleepPath = filepath.Join(dir, "absent", "mem_sleep")
	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err == nil {
		t.Error("a mode the kernel did not take still suspended")
	}
	if readArgs(log) != before {
		t.Error("the failed sleep reached PID 1")
	}
}

// HibernateOnACPower=no: an alarm on AC suspends again instead of
// hibernating; on battery it hibernates.
func TestHibernateOnACPower(t *testing.T) {
	log := stubSlinitctl(t, 0)
	prevAlarm, prevAC := armWakeAlarm, acPower
	t.Cleanup(func() { armWakeAlarm, acPower = prevAlarm, prevAC })
	armWakeAlarm = func(time.Duration) (func() bool, func(), error) {
		return func() bool { return true }, func() {}, nil
	}
	onAC := 2 // two alarms on AC, then the cable is pulled
	acPower = func() bool { onAC--; return onAC >= 0 }

	cfg := defaultSleepConfig()
	cfg.HibernateOnACPower = false
	cfg.SuspendState = []string{"nosuch"}
	m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &cfg}
	if err := m.sleep(sleepVerb{method: "SuspendThenHibernate", state: sthState}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(readArgs(log)), "\n")
	if len(lines) != 4 || !strings.HasSuffix(lines[3], " disk") || strings.HasSuffix(lines[2], " disk") {
		t.Errorf("PID 1 asked %q, want three suspends then a hibernate", lines)
	}
}
