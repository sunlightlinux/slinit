package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// A device belongs to one seat, and systemd hands it only to a session
// on that seat (session_device_verify: sd->device->seat !=
// sd->session->seat is EPERM). Only a session with no seat at all was
// refused here, so on a multi-seat machine the compositor of seat1's
// session could take seat0's keyboard — and, having no VT, was never
// paused out of it.
func TestTakeDeviceRefusesAnotherSeatsDevice(t *testing.T) {
	m := usersBus(t)
	resetDevices()
	defer resetDevices()
	prev := udevRunDir
	udevRunDir = t.TempDir()
	t.Cleanup(func() { udevRunDir = prev })
	if err := os.MkdirAll(filepath.Join(udevRunDir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	// 13:64 is seat0's by default (no ID_SEAT), 13:65 is seat1's.
	fakeSysDev(t, 13, 64, "input", "event0", "null")
	fakeSysDev(t, 13, 65, "input", "event1", "null")
	if err := os.WriteFile(filepath.Join(udevRunDir, "data", "c13:65"), []byte("E:ID_SEAT=seat1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id, seat     string
		minor        uint32
		wantRefusal  bool
		wantInactive bool
	}{
		{"c1", "seat1", 64, true, false},
		{"c1", "seat1", 65, false, false},
		{"c2", "seat0", 65, true, false},
		{"c2", "seat0", 64, false, false},
	} {
		if err := writeJSONAtomic(sessionFile(c.id), SessionRecord{ID: c.id, UserID: 1000, SeatID: c.seat}); err != nil {
			t.Fatal(err)
		}
		so := &sessionObject{m: m, id: c.id}
		if err := so.TakeControl(alice, false); err != nil {
			t.Fatal(err)
		}
		fd, _, err := so.TakeDevice(alice, 13, c.minor)
		if err == nil {
			dbusservice.CloseUnsent(int(fd))
		}
		switch {
		case c.wantRefusal && !denied(err):
			t.Errorf("session on %s took 13:%d: %v, want AccessDenied", c.seat, c.minor, err)
		case !c.wantRefusal && err != nil:
			t.Errorf("session on %s refused its own seat's 13:%d: %v", c.seat, c.minor, err)
		}
	}
}
