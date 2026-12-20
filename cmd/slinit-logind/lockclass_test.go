package main

import (
	"slices"
	"testing"
	"time"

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
	for name, call := range map[string]func(dbus.Sender, dbus.Message, string) *dbus.Error{
		"LockSession": m.LockSession, "UnlockSession": m.UnlockSession,
	} {
		for _, id := range []string{"c1", "c4", "c5", "c6"} {
			if err := call(root, dbus.Message{}, id); err == nil || err.Name != unsupported {
				t.Errorf("%s(%s): %v, want %s", name, id, err, unsupported)
			}
		}
	}
	// A later Lock or Unlock of a session takes the place of one not sent
	// yet, so each step waits for its own signals.
	sent := 0
	step := func(what string, call func() error, n int) {
		if err := call(); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		sent += n
		for end := time.Now().Add(10 * time.Second); len(s.sent()) < sent; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: signals %q, want %d", what, s.sent(), sent)
			}
		}
	}
	answer := func(err *dbus.Error) error {
		if err == nil {
			return nil
		}
		return err
	}
	step("LockSession of a user's session", func() error { return answer(m.LockSession(root, dbus.Message{}, "c2")) }, 1)
	step("UnlockSessions", func() error { return answer(m.UnlockSessions(root, dbus.Message{})) }, 2)
	step("IdleAction=lock", func() error { return answer(m.doAction(actionLock)) }, 2)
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
