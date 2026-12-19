package main

import (
	"slices"
	"testing"

	"github.com/godbus/dbus/v5"
)

// Only a session with a lock screen of its own is told to lock or unlock,
// systemd's SESSION_CLASS_CAN_LOCK: a greeter was sent the signals too,
// by LockSessions and IdleAction=lock among others, and the call for it
// alone answered success.
func TestLockOnlySessionsThatCanLock(t *testing.T) {
	w := newPowerWorld(t, 2)
	s := &sink{}
	m := emitTestManager(t, s)
	m.inhibitors = newInhibitRegistry()
	for id, class := range map[string]string{
		"c1": "greeter", "c2": "user", "c3": "", "c4": "background", "c5": "lock-screen", "c6": "manager",
	} {
		w.session(SessionRecord{ID: id, UserID: 1000, Class: class})
	}
	root := w.caller(":1.root", 0, 10, "")

	const unsupported = "org.freedesktop.DBus.Error.NotSupported"
	for name, call := range map[string]func(dbus.Sender, string) *dbus.Error{
		"LockSession": m.LockSession, "UnlockSession": m.UnlockSession,
	} {
		for _, id := range []string{"c1", "c4", "c5", "c6"} {
			if err := call(root, id); err == nil || err.Name != unsupported {
				t.Errorf("%s(%s): %v, want %s", name, id, err, unsupported)
			}
		}
	}
	if err := m.LockSession(root, "c2"); err != nil {
		t.Errorf("LockSession of a user's session: %v", err)
	}
	if err := m.UnlockSessions(root); err != nil {
		t.Errorf("UnlockSessions: %v", err)
	}
	if err := m.doAction(actionLock); err != nil {
		t.Errorf("IdleAction=lock: %v", err)
	}
	m.emitter.close()

	want := []string{"c2 Lock", "c2 Lock", "c2 Unlock", "c3 Lock", "c3 Unlock"}
	var got []string
	for _, id := range []string{"c1", "c2", "c3", "c4", "c5", "c6"} {
		for _, name := range []string{"Lock", "Unlock"} {
			line := string(sessionPath(id)) + " " + sessionIface + "." + name + " []"
			for _, l := range s.sent() {
				if l == line {
					got = append(got, id+" "+name)
				}
			}
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v\nall: %q", got, want, s.sent())
	}
}
