package main

import (
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// systemd refuses a lock while an operation is under way only when the
// lock is on that operation (method_inhibit: delayed_action->
// inhibit_what & w). A delay lock was refused whatever it was on: one
// on shutdown while the machine was going to sleep or waking, one on
// sleep while a shutdown was being prepared.
func TestDelayLockRefusedOnlyForTheOperationUnderWay(t *testing.T) {
	const busy = "org.freedesktop.login1.OperationInProgress"
	for _, c := range []struct {
		sleeping, shutdown bool
		what               string
		refused            bool
	}{
		{true, false, "sleep", true},
		{true, false, "shutdown", false},
		{true, false, "shutdown:sleep", true},
		{false, true, "shutdown", true},
		{false, true, "sleep", false},
		{false, true, "sleep:shutdown", true},
		{false, false, "shutdown:sleep", false},
	} {
		m := &manager{inhibitors: newInhibitRegistry()}
		fakeBus(t, map[dbus.Sender]uint32{":1.u": 1000})
		m.sleeping, m.preparingForShutdown = c.sleeping, c.shutdown
		fd, err := m.Inhibit(":1.u", dbus.Message{}, c.what, "w", "y", "delay")
		if err == nil {
			// The reply's descriptor, which no reply will take.
			dbusservice.CloseUnsent(int(fd))
		}
		switch {
		case c.refused && (err == nil || err.Name != busy):
			t.Errorf("sleeping=%v shutdown=%v: delay lock on %s: %v, want %s", c.sleeping, c.shutdown, c.what, err, busy)
		case !c.refused && err != nil:
			t.Errorf("sleeping=%v shutdown=%v: delay lock on %s refused: %v", c.sleeping, c.shutdown, c.what, err)
		}
	}
}

// The refusal is for every mode, as systemd's: a block lock taken while
// the machine is already going down holds nothing back, and its holder
// was told it had one.
func TestBlockLockRefusedWhileTheOperationRuns(t *testing.T) {
	const busy = "org.freedesktop.login1.OperationInProgress"
	for _, mode := range []string{"block", "block-weak"} {
		for _, c := range []struct {
			sleeping, shutdown bool
			what               string
			refused            bool
		}{
			{true, false, "sleep", true},
			{true, false, "idle:sleep", true},
			{true, false, "shutdown", false},
			{false, true, "shutdown", true},
			{false, true, "handle-lid-switch", false},
		} {
			m := &manager{inhibitors: newInhibitRegistry()}
			fakeBus(t, map[dbus.Sender]uint32{":1.root": 0})
			m.sleeping, m.preparingForShutdown = c.sleeping, c.shutdown
			fd, err := m.Inhibit(":1.root", dbus.Message{}, c.what, "w", "y", mode)
			if err == nil {
				dbusservice.CloseUnsent(int(fd))
			}
			if got := err != nil && err.Name == busy; got != c.refused {
				t.Errorf("sleeping=%v shutdown=%v: %s lock on %s: %v, want refused %v",
					c.sleeping, c.shutdown, mode, c.what, err, c.refused)
			}
		}
	}
}

// A lock is recorded under the uid and pid that asked for it. When the
// bus cannot say who that is any more, it was recorded as root's; systemd
// fails the call.
func TestInhibitRefusedWithoutCredentials(t *testing.T) {
	w := newPowerWorld(t, 2)
	s := w.caller(":1.u", 1000, 10, "")
	delete(w.pid, s) // gone before the second question
	if _, err := w.m.Inhibit(s, dbus.Message{}, "sleep", "w", "y", "delay"); err == nil {
		t.Errorf("lock taken for a caller without a pid: %+v", w.m.inhibitors.list()[0])
	}

	rec := w.caller(":1.v", 1001, 11, "")
	fd, err := w.m.Inhibit(rec, dbus.Message{}, "sleep", "w", "y", "delay")
	if err != nil {
		t.Fatal(err)
	}
	_ = fd // the reply's descriptor: replyFD closes it
	if in := w.m.inhibitors.list(); len(in) != 1 || in[0].UID != 1001 || in[0].PID != 11 {
		t.Errorf("recorded %+v, want uid 1001 pid 11", in)
	}
}
