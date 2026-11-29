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
	c.parse("[Sleep]\nAllowSuspendThenHibernate=yes\n", "t")
	if !c.allowSTH() {
		t.Error("an explicit AllowSuspendThenHibernate=yes was not honoured")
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
	err := m.sleep(sleepVerb{"Hibernate", "disk"})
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
	if err := m.sleep(sleepVerb{"HybridSleep", "hybrid"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(readArgs(log)); !strings.HasSuffix(got, "suspend --no-coordination hybrid") {
		t.Errorf("PID 1 asked %q, want the hybrid state", got)
	}
}

// fakeRTC gives the test a wakealarm file and a boot clock that jumps by
// slept across the suspend.
func fakeRTC(t *testing.T, slept time.Duration) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "wakealarm")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	prevP, prevC := rtcWakeAlarmPath, bootNow
	rtcWakeAlarmPath = p
	calls := 0
	bootNow = func() time.Duration {
		calls++
		if calls == 1 {
			return time.Hour
		}
		return time.Hour + slept
	}
	t.Cleanup(func() { rtcWakeAlarmPath, bootNow = prevP, prevC })
	return p
}

// Woken by the alarm: hibernate. Woken by the user before it: stay up.
func TestSuspendThenHibernate(t *testing.T) {
	for _, c := range []struct {
		slept     time.Duration
		hibernate bool
	}{{30 * time.Minute, true}, {3 * time.Minute, false}} {
		log := stubSlinitctl(t, 0)
		alarm := fakeRTC(t, c.slept)
		cfg := defaultSleepConfig()
		cfg.HibernateDelay = 30 * time.Minute
		cfg.SuspendState = []string{"nosuchstate"} // falls back to mem
		m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &cfg}

		if err := m.sleep(sleepVerb{"SuspendThenHibernate", sthState}); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(readArgs(log)), "\n")
		if !strings.HasSuffix(lines[0], " mem") {
			t.Errorf("first sleep %q, want mem", lines[0])
		}
		hibernated := len(lines) == 2 && strings.HasSuffix(lines[1], " disk")
		if hibernated != c.hibernate {
			t.Errorf("slept %s: PID 1 asked %q, hibernate want %v", c.slept, lines, c.hibernate)
		}
		if b, _ := os.ReadFile(alarm); string(b) != "0" {
			t.Errorf("RTC alarm left as %q, want cleared", b)
		}
		if m.preparingForSleepNow() {
			t.Error("still announced as preparing after the sleep")
		}
	}
}
