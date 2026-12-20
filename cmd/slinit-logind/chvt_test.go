package main

import (
	"errors"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/polkit"
)

// Switching VTs was open to anyone: an ssh user could flip the console,
// or bring their own inactive local session to the front and with it the
// active session's power rights. It is now polkit's
// org.freedesktop.login1.chvt with its defaults: root, the user of the
// session in the foreground of the seat, and whom polkitd allows.
func TestVTSwitchNeedsActiveLocalSession(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, TTY: "tty2"})
	w.session(SessionRecord{ID: "c5", UserID: 1002, SeatID: "seat0", VTNr: 5, TTY: "tty5"})
	w.session(SessionRecord{ID: "c7", UserID: 1001, Remote: true})
	// A session with no VT: activating it switches nothing, so an allowed
	// call can be made here without touching the console.
	w.session(SessionRecord{ID: "c9", UserID: 1000, SeatID: "seat0"})
	desk := w.caller(":1.desk", 1000, 4242, "c2")
	ssh := w.caller(":1.ssh", 1001, 777, "c7")
	back := w.caller(":1.back", 1002, 555, "c5")
	root := w.caller(":1.root", 0, 1, "")

	for _, c := range []struct {
		name   string
		sender dbus.Sender
		seat   string
		allow  bool
	}{
		{"root", root, "seat0", true},
		{"user of the session in front", desk, "seat0", true},
		{"user in front, another seat", desk, "seat1", false},
		{"ssh user", ssh, "seat0", false},
		{"user of a background session", back, "seat0", false},
		{"unknown caller", ":1.ghost", "seat0", false},
	} {
		err := w.m.mayChvt(c.sender, c.seat, "test", false)
		if c.allow && err != nil {
			t.Errorf("%s: refused: %v", c.name, err)
		}
		if !c.allow && !denied(err) {
			t.Errorf("%s: %v, want AccessDenied", c.name, err)
		}
	}

	so := &sessionObject{m: w.m, id: "c5"}
	seat := &seatObject{m: w.m, id: "seat0"}
	for _, caller := range []dbus.Sender{ssh, back} {
		for name, err := range map[string]*dbus.Error{
			"ActivateSession":       w.m.ActivateSession(caller, dbus.Message{}, "c5"),
			"ActivateSessionOnSeat": w.m.ActivateSessionOnSeat(caller, dbus.Message{}, "c5", "seat0"),
			"Session.Activate":      so.Activate(caller, dbus.Message{}),
			"Seat.ActivateSession":  seat.ActivateSession(caller, dbus.Message{}, "c5"),
			"Seat.SwitchTo":         seat.SwitchTo(caller, dbus.Message{}, 5),
		} {
			if !denied(err) {
				t.Errorf("%s from %s: %v, want AccessDenied", name, caller, err)
			}
		}
	}
	if err := w.m.ActivateSession(desk, dbus.Message{}, "c9"); err != nil {
		t.Errorf("ActivateSession from the user in front: %v", err)
	}
}

// Whoever the rules above refuse is polkit's to decide, and without an
// answer from polkitd the switch is refused.
func TestVTSwitchAsksPolkit(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c7", UserID: 1001, Remote: true})
	ssh := w.caller(":1.ssh", 1001, 777, "c7")
	var asked string
	answer := func(ok bool, err error) {
		w.m.polkit = &polkit.Checker{
			UID: func(s dbus.Sender) (uint32, error) { return w.uid[s], nil },
			Check: func(_ dbus.Sender, action string, _ map[string]string, interactive bool) (bool, bool, error) {
				asked = action
				return ok, false, err
			},
		}
	}
	answer(true, nil)
	if err := w.m.mayChvt(ssh, "seat0", "test", false); err != nil || asked != chvtAction {
		t.Errorf("polkit allows: %v (asked %q)", err, asked)
	}
	answer(false, nil)
	if err := w.m.mayChvt(ssh, "seat0", "test", false); !denied(err) {
		t.Errorf("polkit refuses: %v, want AccessDenied", err)
	}
	answer(false, errors.New("org.freedesktop.DBus.Error.ServiceUnknown"))
	if err := w.m.mayChvt(ssh, "seat0", "test", false); !denied(err) {
		t.Errorf("no polkitd: %v, want AccessDenied", err)
	}
}

func TestStepSession(t *testing.T) {
	recs := []SessionRecord{
		{ID: "c2", SeatID: "seat0", VTNr: 2},
		{ID: "c5", SeatID: "seat0", VTNr: 5},
		{ID: "c7", SeatID: "seat0", VTNr: 7},
		{ID: "c9", SeatID: "seat1", VTNr: 9},
		{ID: "c0", SeatID: "seat0"}, // no VT: never a target
	}
	for _, c := range []struct {
		current uint32
		forward bool
		want    string
	}{
		{2, true, "c5"}, {5, true, "c7"}, {7, true, "c2"}, // wraps
		{7, false, "c5"}, {5, false, "c2"}, {2, false, "c7"}, // wraps back
		{0, true, "c2"}, {3, true, "c5"}, {3, false, "c2"},
	} {
		got, ok := stepSession(recs, "seat0", c.current, c.forward)
		if !ok || got.ID != c.want {
			t.Errorf("from VT %d forward=%v: %q, %v; want %s", c.current, c.forward, got.ID, ok, c.want)
		}
	}
	if _, ok := stepSession(recs[:1], "seat0", 2, true); ok {
		t.Error("a seat with only the current session switched somewhere")
	}
}

// The cycling switches are VT switches, refused to whom SwitchTo refuses.
func TestSwitchStepNeedsChvt(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c7", UserID: 1001, Remote: true})
	ssh := w.caller(":1.ssh", 1001, 777, "c7")
	seat := &seatObject{m: w.m, id: "seat0"}
	if err := seat.SwitchToNext(ssh, dbus.Message{}); !denied(err) {
		t.Errorf("SwitchToNext from ssh: %v", err)
	}
	if err := seat.SwitchToPrevious(ssh, dbus.Message{}); !denied(err) {
		t.Errorf("SwitchToPrevious from ssh: %v", err)
	}
}

// A session is activated through its own seat alone, as in systemd: the
// seat object took any session, and "" for the seat, the caller's own in
// every other call, was taken as no seat to check.
func TestActivateSessionThroughAnotherSeat(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, TTY: "tty2"})
	// No VT, so an allowed call switches nothing.
	w.session(SessionRecord{ID: "c8", UserID: 1000, SeatID: "seat1"})
	w.session(SessionRecord{ID: "c9", UserID: 1000, SeatID: "seat0"})
	root := w.caller(":1.root", 0, 1, "c2")
	w.m.callerSessionFn = func(dbus.Sender, string) (SessionRecord, bool) {
		return SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2}, true
	}
	seat0 := &seatObject{m: w.m, id: "seat0"}
	const notOn, noSeat = "org.freedesktop.login1.SessionNotOnSeat", "org.freedesktop.login1.NoSuchSeat"
	for _, c := range []struct {
		what string
		err  *dbus.Error
		want string
	}{
		{"seat0's object, its session", seat0.ActivateSession(root, dbus.Message{}, "c9"), ""},
		{"seat0's object, seat1's session", seat0.ActivateSession(root, dbus.Message{}, "c8"), notOn},
		{"seat0, its session", w.m.ActivateSessionOnSeat(root, dbus.Message{}, "c9", "seat0"), ""},
		{"seat0, seat1's session", w.m.ActivateSessionOnSeat(root, dbus.Message{}, "c8", "seat0"), notOn},
		{"the caller's seat, its session", w.m.ActivateSessionOnSeat(root, dbus.Message{}, "c9", ""), ""},
		{"the caller's seat, seat1's session", w.m.ActivateSessionOnSeat(root, dbus.Message{}, "c8", ""), notOn},
		{"no such seat", w.m.ActivateSessionOnSeat(root, dbus.Message{}, "c9", "seat7"), noSeat},
	} {
		got := ""
		if c.err != nil {
			got = c.err.Name
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}
