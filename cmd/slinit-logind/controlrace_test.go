package main

import (
	"testing"

	"github.com/godbus/dbus/v5"
)

// TakeControl read the session's record, asked the bus daemon who the
// caller was, and then took control, with nothing held in between. A
// session that ended meanwhile had its control released before it was
// taken, so the control, and on a seat with VTs the VT in graphics mode
// with its keyboard off, stayed held for a session that no longer
// existed, until the caller left the bus.
func TestTakeControlOfASessionThatEndsMeanwhile(t *testing.T) {
	m := usersBus(t)
	resetDevices()
	t.Cleanup(resetDevices)
	if err := writeJSONAtomic(sessionFile("c1"), SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0"}); err != nil {
		t.Fatal(err)
	}
	asked := senderUID
	senderUID = func(mm *manager, s dbus.Sender) (uint32, error) {
		// The session ends while the bus daemon is asked.
		if err := m.releaseSession("c1"); err != nil {
			t.Errorf("ending the session: %v", err)
		}
		return asked(mm, s)
	}
	t.Cleanup(func() { senderUID = asked })

	err := (&sessionObject{m: m, id: "c1"}).TakeControl(alice, false)
	if err == nil || err.Name != "org.freedesktop.login1.NoSuchSession" {
		t.Errorf("TakeControl of a session that ended: %v, want NoSuchSession", err)
	}
	devicesMu.Lock()
	defer devicesMu.Unlock()
	if sd := devices["c1"]; sd != nil {
		t.Errorf("control is held for a session that is gone: %+v", sd)
	}
}
