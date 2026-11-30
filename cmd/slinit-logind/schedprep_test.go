package main

import (
	"sync/atomic"
	"testing"
	"time"
)

// A shutdown scheduled through logind is announced (PrepareForShutdown,
// delay locks waited for) before its time, withdrawn on cancel, and not
// announced at all once PID 1 no longer has it.
func TestScheduledShutdownHandshake(t *testing.T) {
	var stillScheduled atomic.Bool
	stillScheduled.Store(true)
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) {
		return ScheduledShutdown{Type: "reboot"}, stillScheduled.Load()
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() {
		m.cancelScheduledPrepare()
		queryScheduledFn = old
	})

	m.buttons = defaultButtonConfig()
	m.buttons.InhibitDelayMax = 100 * time.Millisecond

	at := time.Now().Add(300 * time.Millisecond) // the handshake starts at once
	m.armScheduledPrepare("reboot", at)
	waitUntil(t, 2*time.Second, "PrepareForShutdown before the scheduled time", func() bool {
		p, kind := m.preparingForShutdownNow()
		return p && kind == "reboot"
	})
	if time.Now().After(at) {
		t.Error("announced only after the scheduled time")
	}
	m.cancelScheduledPrepare()
	if p, _ := m.preparingForShutdownNow(); p {
		t.Error("a cancel left PreparingForShutdown set")
	}

	// Cancelled in PID 1 behind logind's back: nothing announced.
	stillScheduled.Store(false)
	m.armScheduledPrepare("reboot", time.Now().Add(150*time.Millisecond))
	time.Sleep(400 * time.Millisecond)
	if p, _ := m.preparingForShutdownNow(); p {
		t.Error("announced a shutdown PID 1 no longer has")
	}
}

// If the machine is still up well after the time, the warning goes.
func TestScheduledShutdownBackstop(t *testing.T) {
	old, oldB := queryScheduledFn, scheduledBackstop
	queryScheduledFn = func() (ScheduledShutdown, bool) { return ScheduledShutdown{Type: "poweroff"}, true }
	scheduledBackstop = 100 * time.Millisecond
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() {
		m.cancelScheduledPrepare()
		queryScheduledFn, scheduledBackstop = old, oldB
	})
	m.buttons = defaultButtonConfig()
	m.buttons.InhibitDelayMax = 10 * time.Millisecond
	m.armScheduledPrepare("poweroff", time.Now())
	waitUntil(t, 2*time.Second, "the announcement", func() bool { p, _ := m.preparingForShutdownNow(); return p })
	waitUntil(t, 2*time.Second, "the backstop to withdraw it", func() bool { p, _ := m.preparingForShutdownNow(); return !p })
}
