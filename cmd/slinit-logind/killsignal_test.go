package main

import (
	"testing"

	"github.com/godbus/dbus/v5"
)

// A signal number the kernel does not have is the caller's mistake, and
// systemd answers it with InvalidArgs ("Invalid signal N") on each of
// the four kill calls. They answered success and signalled nobody: kill(2)
// with 0 only probes, and with anything past 64 fails, unreported.
func TestKillRefusesInvalidSignals(t *testing.T) {
	m := usersBus(t)
	inScope(t)
	if err := writeJSONAtomic(sessionFile("c1"), SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0",
		LeaderPID: 4242, Scope: testScope}); err != nil {
		t.Fatal(err)
	}
	so := &sessionObject{m: m, id: "c1"}
	uo := &userObject{m: m, uid: 1000}
	for _, sig := range []int32{0, -1, 65, 1000} {
		for name, err := range map[string]*dbus.Error{
			"KillSession":  m.KillSession(root, "c1", "all", sig),
			"Session.Kill": so.Kill(root, "leader", sig),
			"KillUser":     m.KillUser(root, 1000, sig),
			"User.Kill":    uo.Kill(root, sig),
		} {
			if err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
				t.Errorf("%s(signal %d): got %v, want InvalidArgs", name, sig, err)
			}
		}
	}
	// A real signal still goes through (nobody is in the fake scope).
	if err := m.KillSession(root, "c1", "all", 15); err != nil {
		t.Errorf("KillSession(SIGTERM): %v", err)
	}
	if err := m.KillUser(root, 1000, 64); err != nil {
		t.Errorf("KillUser(64): %v", err)
	}
}
