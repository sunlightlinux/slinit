package main

import (
	"os"
	"path/filepath"
	"testing"
)

// GetSeat answered a path for any name at all, so `loginctl seat-status
// seat9` on a machine with only seat0 got an object path to an object
// that does not exist, and then a confusing UnknownObject from GetAll,
// where systemd-logind answers NoSuchSeat as GetSession and GetUser do.
func TestGetSeatRefusesUnknownSeat(t *testing.T) {
	orig := stateRoot
	stateRoot = t.TempDir()
	t.Cleanup(func() { stateRoot = orig })
	if err := os.MkdirAll(filepath.Join(stateRoot, "seats"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(filepath.Join(stateRoot, "seats", "seat0.json"), Seat{ID: "seat0"}); err != nil {
		t.Fatal(err)
	}
	m := &manager{}
	if p, err := m.GetSeat("", "seat0"); err != nil || p != seatPath("seat0") {
		t.Errorf("GetSeat(seat0) = %q, %v", p, err)
	}
	for _, id := range []string{"seat9", "../seats/seat0"} {
		p, err := m.GetSeat("", id)
		if err == nil || err.Name != "org.freedesktop.login1.NoSuchSeat" {
			t.Errorf("GetSeat(%q) = %q, %v; want NoSuchSeat", id, p, err)
		}
	}
}
