package main

import (
	"testing"
	"time"
)

// A shutdown PID 1 refused withdraws its warning before another one can
// begin: a request let in between the two sent its
// PrepareForShutdown(true) first, and the false that followed told every
// client the shutdown under way was off.
func TestRefusedShutdownWithdrawnBeforeTheNext(t *testing.T) {
	m := emitTestManager(t, &sink{})
	m.inhibitors = newInhibitRegistry()
	stubShutdown(t, 1)
	if busy, _ := m.claimShutdown("reboot"); busy {
		t.Fatal("busy with nothing under way")
	}

	// Held, the queue keeps the withdrawal from being made.
	m.emitter.critMu.Lock()
	done := make(chan bool, 1)
	go func() { done <- m.finishShutdown(slinitctlPath, "reboot", nil) }()
	waitUntil(t, 10*time.Second, "the refusal to be seen", func() bool {
		preparing, _ := m.preparingForShutdownNow()
		return !preparing
	})
	// What claimShutdown takes first.
	if m.sched.mu.TryLock() {
		m.sched.mu.Unlock()
		t.Error("another shutdown can begin before the refused one is withdrawn")
	}
	m.emitter.critMu.Unlock()
	if <-done {
		t.Error("the refused shutdown was reported as taken")
	}
	if busy, _ := m.claimShutdown("poweroff"); busy {
		t.Error("still busy after the withdrawal")
	}
}
