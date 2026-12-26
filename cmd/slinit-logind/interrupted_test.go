package main

import (
	"os"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// busConn is a connection of its own to the bus at addr.
func busConn(t *testing.T, addr string) *dbus.Conn {
	t.Helper()
	c, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// A daemon that ended between PrepareForSleep(true) and (false) left every
// client that acts on them, NetworkManager for one, waiting for a resume
// that never came. The next daemon tells them; so for a shutdown.
func TestInterruptedOperationIsWithdrawnByTheNextDaemon(t *testing.T) {
	sessionRoots(t)
	orig := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) { return ScheduledShutdown{}, false }
	t.Cleanup(func() { queryScheduledFn = orig })
	addr := dbustest.PrivateBus(t)

	// The daemon that goes: it has announced both, and gets no further.
	before := &manager{conn: busConn(t, addr), inhibitors: newInhibitRegistry()}
	if !before.announceSleep(true).wait(10*time.Second) || !before.announceShutdown(true, "poweroff").wait(10*time.Second) {
		t.Fatal("not announced: the test shows nothing")
	}
	before.conn.Close()

	client := busConn(t, addr)
	if err := client.AddMatchSignal(dbus.WithMatchInterface(iface), dbus.WithMatchSender(busName)); err != nil {
		t.Fatal(err)
	}
	signals := make(chan *dbus.Signal, 64)
	client.Signal(signals)

	start := func() map[string][]any {
		t.Helper()
		m := &manager{conn: busConn(t, addr), inhibitors: newInhibitRegistry()}
		if err := m.takeNames(closedChan()); err != nil {
			t.Fatal(err)
		}
		// The last signal of the start: what came before it is all.
		m.emit(dbus.ObjectPath(objPath), iface+".SeatNew", "seat0", seatPath("seat0"))
		got := map[string][]any{}
		for {
			select {
			case s := <-signals:
				if s.Name == iface+".SeatNew" {
					m.conn.Close()
					return got
				}
				got[s.Name] = append(got[s.Name], s.Body[0])
			case <-time.After(10 * time.Second):
				t.Fatal("the end of the start did not come through")
			}
		}
	}
	got := start()
	for _, name := range []string{"PrepareForSleep", "PrepareForShutdown", "PrepareForShutdownWithMetadata"} {
		if v := got[iface+"."+name]; len(v) != 1 || v[0] != false {
			t.Errorf("%s after the restart: %v, want one false", name, v)
		}
	}
	// Once only: the daemon after that has nothing to withdraw.
	if got := start(); len(got) != 0 {
		t.Errorf("a start with nothing interrupted sent %v", got)
	}
}

// An operation that ended leaves nothing for the next daemon to withdraw,
// and one begun by the time the notes are looked at is not cut short.
func TestOnlyInterruptedOperationsAreWithdrawn(t *testing.T) {
	sessionRoots(t)
	m := &manager{conn: busConn(t, dbustest.PrivateBus(t)), inhibitors: newInhibitRegistry()}
	m.announceSleep(true)
	m.announceSleep(false)
	m.announceShutdown(true, "reboot")
	m.announceShutdown(false, "")
	ents, err := os.ReadDir(stateRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if !e.IsDir() {
			t.Errorf("%s left after both had ended", e.Name())
		}
	}

	m.mu.Lock()
	m.sleeping = true
	m.mu.Unlock()
	m.announceSleep(true)
	if busy, _ := m.claimShutdown("reboot"); !busy {
		t.Fatal("a shutdown was let in during a sleep")
	}
	m.withdrawInterrupted()
	if !m.preparingForSleepNow() || !m.busy() || !fileExists(notePath(sleepNote)) {
		t.Error("the sleep under way was withdrawn")
	}
}
