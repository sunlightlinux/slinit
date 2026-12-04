package main

import (
	"testing"
)

// A user session may share a VT with the greeter it was started from
// (busyReason lets it), and activeSessionOnSeat then takes the newer one
// as the seat's active session. "Newer" was the later one in
// loadSessionRecords' order, which is the file names' order: c10.json
// sorts before c9.json, so once session ids reach two digits the greeter
// c9 counted as newer than the user's c10. The user then was not the
// active local session: no power menu, no VT switching, and the seat's
// uaccess devices went to the greeter's user.
func TestNewestSessionOnSharedVTPastC9(t *testing.T) {
	w := newPowerWorld(t, 1)
	w.session(SessionRecord{ID: "c9", UserID: 120, SeatID: "seat0", VTNr: 1, Class: "greeter"})
	w.session(SessionRecord{ID: "c10", UserID: 1000, SeatID: "seat0", VTNr: 1, Class: "user", Type: "wayland"})
	desk := w.caller(":1.desk", 1000, 4242, "c10")

	if got, ok := activeSessionOnSeat(loadSessionRecords(), "seat0"); !ok || got.ID != "c10" {
		t.Errorf("greeter c9 and user c10 share tty1: active = %q, want the newer, c10", got.ID)
	}
	if err := w.m.mayPower(desk, "poweroff"); err != nil {
		t.Errorf("poweroff from the user of c10, in front on tty1: refused: %v", err)
	}

	// With the VT unknown the newest session on the seat is the active one.
	currentVT.Store(0)
	if got, ok := activeSessionOnSeat(loadSessionRecords(), "seat0"); !ok || got.ID != "c10" {
		t.Errorf("VT unknown: active = %q, want the newest, c10", got.ID)
	}
}
