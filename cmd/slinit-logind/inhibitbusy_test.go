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
