package main

import (
	"testing"

	"github.com/godbus/dbus/v5"
)

// The lookups answer systemd's error names with systemd's messages, a
// string as an error's body should be: GetUserByPID answered
// NoSessionForPID, and GetUser and GetSessionByPID carried a bare number
// as the error's body, which a client reads as no message at all.
func TestLookupErrorsAreSystemds(t *testing.T) {
	m := usersBus(t)
	const nopid = 0x3ffffff0 // past pid_max: no such process
	for _, c := range []struct {
		what, name, msg string
		err             *dbus.Error
	}{
		{"GetUserByPID", "org.freedesktop.login1.NoUserForPID",
			"PID 1073741808 does not belong to any logged in user or lingering user", second(m.GetUserByPID(alice, nopid))},
		{"GetSessionByPID", "org.freedesktop.login1.NoSessionForPID",
			"PID 1073741808 does not belong to any known session", second(m.GetSessionByPID(alice, nopid))},
		{"GetUser", "org.freedesktop.login1.NoSuchUser",
			"User ID 4242 is not logged in or lingering", second(m.GetUser(alice, 4242))},
		{"GetSession", "org.freedesktop.login1.NoSuchSession",
			"No session 'c99' known", second(m.GetSession(alice, "c99"))},
		{"GetSeat", "org.freedesktop.login1.NoSuchSeat",
			"No seat 'seat9' known", second(m.GetSeat(alice, "seat9"))},
	} {
		if c.err == nil || c.err.Name != c.name {
			t.Errorf("%s: %v, want %s", c.what, c.err, c.name)
			continue
		}
		if len(c.err.Body) != 1 || c.err.Body[0] != c.msg {
			t.Errorf("%s: body %#v, want %q", c.what, c.err.Body, c.msg)
		}
	}
}

func second(_ dbus.ObjectPath, err *dbus.Error) *dbus.Error { return err }
