package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/godbus/dbus/v5"
)

// What the Manager's calls take for a session, a user and a seat, as
// systemd's manager_get_session_from_creds and its two siblings do.

// A user who is not logged in and a seat there is not are refused;
// terminating or signalling them answered success.
func TestUnknownUserAndSeatRefused(t *testing.T) {
	m := usersBus(t)
	for name, c := range map[string]struct {
		err  *dbus.Error
		want string
	}{
		"TerminateUser":       {m.TerminateUser(root, dbus.Message{}, 4711), "org.freedesktop.login1.NoSuchUser"},
		"KillUser":            {m.KillUser(root, dbus.Message{}, 4711, 15), "org.freedesktop.login1.NoSuchUser"},
		"TerminateSeat":       {m.TerminateSeat(root, dbus.Message{}, "seat7"), "org.freedesktop.login1.NoSuchSeat"},
		"TerminateSeat(name)": {m.TerminateSeat(root, dbus.Message{}, "../seat0"), "org.freedesktop.login1.NoSuchSeat"},
	} {
		if c.err == nil || c.err.Name != c.want {
			t.Errorf("%s of what does not exist: %v, want %s", name, c.err, c.want)
		}
	}

	// A lingering user has a record and no session: known.
	if err := os.MkdirAll(filepath.Join(stateRoot, "users"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(userFile(4712), UserRecord{UID: 4712}); err != nil {
		t.Fatal(err)
	}
	if err := m.KillUser(root, dbus.Message{}, 4712, 15); err != nil {
		t.Errorf("KillUser of a lingering user: %v", err)
	}
}

// "" and "self" are the caller's own session, "auto" that or its user's
// display session; what loginctl sends when it is given no argument.
// The caller is authorized for the session found, as for any other.
func TestOwnSessionNames(t *testing.T) {
	m := usersBus(t)
	withSession(t, "c2", 1001)
	var asked []string
	m.callerSessionFn = func(s dbus.Sender, name string) (SessionRecord, bool) {
		asked = append(asked, name)
		switch s {
		case alice:
			return SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0"}, true
		case bob: // a process of bob's that sits in alice's session
			return SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0"}, true
		}
		return SessionRecord{}, false
	}
	calls := map[string]func(s dbus.Sender, id string) *dbus.Error{
		"GetSession":    func(s dbus.Sender, id string) *dbus.Error { _, err := m.GetSession(s, id); return err },
		"LockSession":   func(s dbus.Sender, id string) *dbus.Error { return m.LockSession(s, dbus.Message{}, id) },
		"UnlockSession": func(s dbus.Sender, id string) *dbus.Error { return m.UnlockSession(s, dbus.Message{}, id) },
		"KillSession":   func(s dbus.Sender, id string) *dbus.Error { return m.KillSession(s, dbus.Message{}, id, "leader", 15) },
	}
	for name, call := range calls {
		for id, resolves := range map[string]string{"": "self", "self": "self", "auto": "auto"} {
			asked = nil
			if err := call(alice, id); err != nil && err.Name == "org.freedesktop.login1.NoSuchSession" {
				t.Errorf("%s(%q): %v", name, id, err)
			}
			if !slices.Equal(asked, []string{resolves}) {
				t.Errorf("%s(%q) looked up %v, want %q once", name, id, asked, resolves)
			}
			if err := call(ghost, id); err == nil || err.Name != "org.freedesktop.login1.NoSessionForPID" {
				t.Errorf("%s(%q) from no session: %v, want NoSessionForPID", name, id, err)
			}
			if name != "GetSession" {
				if err := call(bob, id); !denied(err) {
					t.Errorf("%s(%q) on another user's session: %v, want AccessDenied", name, id, err)
				}
			}
		}
	}
	if err := m.TerminateSession(alice, dbus.Message{}, ""); err != nil {
		t.Errorf("TerminateSession(\"\"): %v", err)
	}
	if sessionExistsLocked("c1") || !sessionExistsLocked("c2") {
		t.Error("TerminateSession(\"\") did not end the caller's session alone")
	}
}

// UID_INVALID is the caller's own user, "", "self" and "auto" the seat of
// its session.
func TestOwnUserAndSeatNames(t *testing.T) {
	for _, name := range []string{"user", "", "self", "auto"} {
		m := usersBus(t)
		withSession(t, "c2", 1001)
		withSession(t, "c9", 0)
		if err := writeJSONAtomic(sessionFile("c2"), SessionRecord{ID: "c2", UserID: 1001, SeatID: "seat1"}); err != nil {
			t.Fatal(err)
		}
		if err := writeJSONAtomic(sessionFile("c9"), SessionRecord{ID: "c9", SeatID: "seat1"}); err != nil {
			t.Fatal(err)
		}
		_ = os.MkdirAll(filepath.Join(stateRoot, "users"), 0o755)
		if err := writeJSONAtomic(userFile(0), UserRecord{}); err != nil {
			t.Fatal(err)
		}
		m.callerSessionFn = func(dbus.Sender, string) (SessionRecord, bool) {
			return SessionRecord{ID: "c9", UserID: 0, SeatID: "seat1"}, true
		}
		var err *dbus.Error
		left := []string{"c1"}
		if name == "user" {
			err = m.TerminateUser(root, dbus.Message{}, ^uint32(0))
			left = []string{"c1", "c2"}
		} else {
			err = m.TerminateSeat(root, dbus.Message{}, name)
		}
		if err != nil {
			t.Errorf("%q: %v", name, err)
		}
		var got []string
		for _, r := range loadSessionRecords() {
			got = append(got, r.ID)
		}
		slices.Sort(got)
		if !slices.Equal(got, left) {
			t.Errorf("%q: sessions left %v, want %v", name, got, left)
		}
	}
}

// GetSeat too takes "auto" for the seat of the caller's session or else
// of its user's display session: it looked at the former alone, so a
// service of the user's service manager got no answer.
func TestGetSeatAuto(t *testing.T) {
	m := usersBus(t)
	if err := os.MkdirAll(filepath.Join(stateRoot, "seats"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(stateRoot, "seats", "seat0.json"), Seat{ID: "seat0"}); err != nil {
		t.Fatal(err)
	}
	m.callerSessionFn = func(_ dbus.Sender, name string) (SessionRecord, bool) {
		return SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0"}, name == "auto"
	}
	if got, err := m.GetSeat(alice, "auto"); err != nil || got != seatPath("seat0") {
		t.Errorf("GetSeat(auto) from outside a session = %q, %v; want seat0", got, err)
	}
	for _, id := range []string{"", "self"} {
		if _, err := m.GetSeat(alice, id); err == nil || err.Name != "org.freedesktop.login1.NoSessionForPID" {
			t.Errorf("GetSeat(%q) from outside a session: %v, want NoSessionForPID", id, err)
		}
	}
}
