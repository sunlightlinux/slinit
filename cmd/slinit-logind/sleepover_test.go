package main

import (
	"net"
	"reflect"
	"testing"

	"github.com/godbus/dbus/v5"
)

// A screen locker takes its delay lock again when PrepareForSleep(false)
// tells it the sleep is over. The sleep was marked over only after that
// signal had been queued, so a locker quick to answer was refused with
// OperationInProgress and held no lock for the next suspend. systemd
// sends the signal and clears the operation in one step of its loop, so
// no call can come between; here the two are one step under the lock
// the Inhibit check takes. Whoever sees the signal sees the sleep over.
func TestSleepIsOverWhenPrepareForSleepFalseIsWritten(t *testing.T) {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	conn, err := dbus.NewConn(a)
	if err != nil {
		t.Fatal(err)
	}
	m := &manager{conn: conn}
	var atFalse []*dbus.Error
	var busyAtFalse []bool
	written := make(chan struct{})
	send := func(path dbus.ObjectPath, name string, values ...any) error {
		if name == iface+".PrepareForSleep" && reflect.DeepEqual(values, []any{false}) {
			// What a locker's Inhibit("sleep", ..., "delay") and a
			// second Suspend meet on receiving it.
			atFalse = append(atFalse, m.inhibitDelayBusy("sleep"))
			busyAtFalse = append(busyAtFalse, m.busy())
			close(written)
		}
		return nil
	}
	// The sleep goes no further than its announcement until the signal
	// is written: a client is that quick when the daemon is not.
	prev := sleepAnnouncedOver
	sleepAnnouncedOver = func() { <-written }
	t.Cleanup(func() { sleepAnnouncedOver = prev })
	e, _ := quietEmitter(t, send, 64)
	m.emitOnce.Do(func() { m.emitter = e })
	sleepTestSetup(t, m, 0)

	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err != nil {
		t.Fatal(err)
	}
	m.emitter.close()
	if len(atFalse) != 1 {
		t.Fatalf("PrepareForSleep(false) written %d times, want 1", len(atFalse))
	}
	if atFalse[0] != nil {
		t.Errorf("a delay lock taken on PrepareForSleep(false) is refused: %v", atFalse[0])
	}
	if busyAtFalse[0] {
		t.Error("a sleep requested on PrepareForSleep(false) is refused: one is still marked in progress")
	}
	if m.preparingForSleepNow() {
		t.Error("PreparingForSleep is still true after the sleep")
	}
}

// The sleep that PrepareForSleep(false) lets in is not the first one's
// to end. sleep() still cleared m.sleeping when it returned, after the
// announcement had cleared it and let a Suspend sent on the signal
// claim it: the second sleep then ran unmarked, a third was accepted
// beside it, and delay locks were granted in the middle of it.
func TestSleepReturningDoesNotEndTheNextSleep(t *testing.T) {
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	conn, err := dbus.NewConn(a)
	if err != nil {
		t.Fatal(err)
	}
	m := &manager{conn: conn}
	e, _ := quietEmitter(t, func(dbus.ObjectPath, string, ...any) error { return nil }, 64)
	m.emitOnce.Do(func() { m.emitter = e })
	sleepTestSetup(t, m, 0)

	// A second Suspend, sent on the signal, claims the operation
	// before the first sleep() has returned.
	prev := sleepAnnouncedOver
	sleepAnnouncedOver = func() {
		m.mu.Lock()
		if m.sleeping {
			t.Error("the first sleep is still marked in progress after its announcement")
		}
		m.sleeping = true
		m.mu.Unlock()
	}
	t.Cleanup(func() { sleepAnnouncedOver = prev })

	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err != nil {
		t.Fatal(err)
	}
	m.emitter.close()
	if !m.busy() {
		t.Error("the first sleep, returning, ended the second: no operation is marked in progress")
	}
	if derr := m.inhibitDelayBusy("sleep"); derr == nil {
		t.Error("a delay lock on sleep is granted while the second sleep is under way")
	}
}
