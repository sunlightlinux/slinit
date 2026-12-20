package main

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// A shutdown scheduled through logind is announced (PrepareForShutdown,
// delay locks waited for) before its time, withdrawn on cancel, and not
// announced at all once PID 1 no longer has it.
func TestScheduledShutdownHandshake(t *testing.T) {
	var stillScheduled atomic.Bool
	var schedAt atomic.Int64
	stillScheduled.Store(true)
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) {
		return ScheduledShutdown{Type: "reboot", USec: uint64(schedAt.Load())}, stillScheduled.Load()
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() {
		m.cancelScheduledPrepare()
		queryScheduledFn = old
	})

	m.buttons = defaultButtonConfig()
	m.buttons.InhibitDelayMax = 100 * time.Millisecond

	at := time.Now().Add(300 * time.Millisecond) // the handshake starts at once
	schedAt.Store(at.UnixMicro())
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

	// Moved in PID 1 behind logind's back (shutdown -r +60): nothing
	// announced at the old time.
	at = time.Now().Add(150 * time.Millisecond)
	schedAt.Store(at.Add(time.Hour).UnixMicro())
	m.armScheduledPrepare("reboot", at)
	time.Sleep(400 * time.Millisecond)
	if p, _ := m.preparingForShutdownNow(); p {
		t.Error("announced a shutdown PID 1 moved an hour later")
	}

	// Cancelled in PID 1 behind logind's back: nothing announced.
	stillScheduled.Store(false)
	at = time.Now().Add(150 * time.Millisecond)
	schedAt.Store(at.UnixMicro())
	m.armScheduledPrepare("reboot", at)
	time.Sleep(400 * time.Millisecond)
	if p, _ := m.preparingForShutdownNow(); p {
		t.Error("announced a shutdown PID 1 no longer has")
	}
}

// If the machine is still up well after the time, the warning goes.
func TestScheduledShutdownBackstop(t *testing.T) {
	old, oldB := queryScheduledFn, scheduledBackstop
	at := time.Now()
	queryScheduledFn = func() (ScheduledShutdown, bool) {
		return ScheduledShutdown{Type: "poweroff", USec: uint64(at.UnixMicro())}, true
	}
	scheduledBackstop = 100 * time.Millisecond
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() {
		m.cancelScheduledPrepare()
		queryScheduledFn, scheduledBackstop = old, oldB
	})
	m.buttons = defaultButtonConfig()
	m.buttons.InhibitDelayMax = 10 * time.Millisecond
	m.armScheduledPrepare("poweroff", at)
	waitUntil(t, 2*time.Second, "the announcement", func() bool { p, _ := m.preparingForShutdownNow(); return p })
	waitUntil(t, 2*time.Second, "the backstop to withdraw it", func() bool { p, _ := m.preparingForShutdownNow(); return !p })
}

// An immediate shutdown in the warning window takes the warning over
// instead of being refused as already in progress.
func TestImmediateShutdownTakesOverTheWarning(t *testing.T) {
	at := time.Now().Add(time.Minute)
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) {
		return ScheduledShutdown{Type: "reboot", USec: uint64(at.UnixMicro())}, true
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() { m.cancelScheduledPrepare(); queryScheduledFn = old })
	m.buttons = defaultButtonConfig()
	m.buttons.InhibitDelayMax = 2 * time.Minute // the window is open at once
	m.armScheduledPrepare("reboot", at)
	waitUntil(t, 2*time.Second, "the warning", func() bool { p, _ := m.preparingForShutdownNow(); return p })
	busy, took := m.claimShutdown("reboot")
	if busy || !took {
		t.Errorf("claim in the warning window: busy=%v took=%v", busy, took)
	}
	if p, kind := m.preparingForShutdownNow(); !p || kind != "reboot" {
		t.Error("the immediate shutdown does not own the preparation")
	}
	// A second immediate shutdown is busy now.
	if busy, _ := m.claimShutdown("poweroff"); !busy {
		t.Error("a second immediate shutdown was not refused")
	}
	m.sched.mu.Lock()
	timer, prepared := m.sched.timer, m.sched.prepared
	m.sched.mu.Unlock()
	if timer != nil || prepared {
		t.Error("the schedule's timer survived the takeover")
	}
}

// A cancel when PID 1 has nothing scheduled (slinitctl shutdown -c got
// there first) still withdraws the warning this daemon gave.
func TestCancelWithdrawsAWarningPID1Forgot(t *testing.T) {
	at := time.Now().Add(time.Minute)
	var scheduled atomic.Bool
	scheduled.Store(true)
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) {
		return ScheduledShutdown{Type: "reboot", USec: uint64(at.UnixMicro())}, scheduled.Load()
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() { m.cancelScheduledPrepare(); queryScheduledFn = old })
	m.buttons = defaultButtonConfig()
	m.buttons.InhibitDelayMax = 2 * time.Minute
	m.armScheduledPrepare("reboot", at)
	waitUntil(t, 2*time.Second, "the warning", func() bool { p, _ := m.preparingForShutdownNow(); return p })
	scheduled.Store(false)
	if ok, err := m.CancelScheduledShutdown(":1.x", dbus.Message{}); ok || err != nil {
		t.Errorf("cancel with nothing in PID 1 = %v, %v", ok, err)
	}
	if p, _ := m.preparingForShutdownNow(); p {
		t.Error("PreparingForShutdown left set")
	}
}

// While a sleep runs, an immediate shutdown is refused and the schedule
// keeps its warning and timers.
func TestClaimDuringSleepKeepsTheSchedule(t *testing.T) {
	at := time.Now().Add(time.Minute)
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) {
		return ScheduledShutdown{Type: "reboot", USec: uint64(at.UnixMicro())}, true
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() { m.cancelScheduledPrepare(); queryScheduledFn = old })
	m.buttons = defaultButtonConfig()
	m.buttons.InhibitDelayMax = 2 * time.Minute
	m.armScheduledPrepare("reboot", at)
	waitUntil(t, 2*time.Second, "the warning", func() bool { p, _ := m.preparingForShutdownNow(); return p })
	m.mu.Lock()
	m.sleeping = true
	m.mu.Unlock()
	if busy, took := m.claimShutdown("poweroff"); !busy || took {
		t.Errorf("claim during sleep: busy=%v took=%v", busy, took)
	}
	m.sched.mu.Lock()
	prepared, backstop := m.sched.prepared, m.sched.backstop
	m.sched.mu.Unlock()
	if !prepared || backstop == nil {
		t.Error("the schedule lost its warning to a refused shutdown")
	}
}

// When the warning's time comes during a sleep, the handshake retries
// and announces the shutdown once the sleep is over.
func TestScheduledPrepareRetriesAfterSleep(t *testing.T) {
	at := time.Now().Add(time.Minute)
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) {
		return ScheduledShutdown{Type: "reboot", USec: uint64(at.UnixMicro())}, true
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() { m.cancelScheduledPrepare(); queryScheduledFn = old })
	m.buttons = defaultButtonConfig()
	m.buttons.InhibitDelayMax = 2 * time.Minute
	m.mu.Lock()
	m.sleeping = true
	m.mu.Unlock()
	m.armScheduledPrepare("reboot", at)
	time.Sleep(300 * time.Millisecond)
	if p, _ := m.preparingForShutdownNow(); p {
		t.Fatal("announced during the sleep")
	}
	m.mu.Lock()
	m.sleeping = false
	m.mu.Unlock()
	waitUntil(t, 3*time.Second, "the announcement after the sleep", func() bool { p, _ := m.preparingForShutdownNow(); return p })
}
