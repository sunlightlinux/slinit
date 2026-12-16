package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5/prop"
)

// realSeatHasMasterDevice is the probe as built; TestMain stubs it.
var realSeatHasMasterDevice = seatHasMasterDevice

// fakeSeatCaps makes every seat have VTs (seat0 only, as the real
// probe) and a master device as told, with nothing latched.
func fakeSeatCaps(t *testing.T, tty, graphical bool) {
	t.Helper()
	origVTs, origMaster := seatHasVTs, seatHasMasterDevice
	seatHasVTs = func(id string) bool { return tty && id == "seat0" }
	seatHasMasterDevice = func(string) bool { return graphical }
	resetGraphicalLatch()
	t.Cleanup(func() {
		seatHasVTs, seatHasMasterDevice = origVTs, origMaster
		resetGraphicalLatch()
	})
}

func resetGraphicalLatch() {
	graphicalSeats.Lock()
	graphicalSeats.m = nil
	graphicalSeats.Unlock()
}

// The probe reads udev's master-of-seat tag and the device's ID_SEAT,
// and without udev's database falls back to sysfs for seat0.
func TestSeatHasMasterDevice(t *testing.T) {
	origUdev, origSys := udevRunDir, sysClassDir
	t.Cleanup(func() { udevRunDir, sysClassDir = origUdev, origSys })
	udevRunDir, sysClassDir = t.TempDir(), t.TempDir()
	mk := func(root, rel, body string) {
		t.Helper()
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	probe := realSeatHasMasterDevice

	// No udev database, no sysfs devices: a headless machine.
	if probe("seat0") {
		t.Error("graphical with no device anywhere")
	}
	// Fallback: a DRM card in sysfs makes seat0 graphical, no other.
	mk(sysClassDir, "drm/card0/dev", "226:0\n")
	if !probe("seat0") || probe("seat1") {
		t.Error("sysfs fallback: want seat0 only")
	}
	// With udev's tag index present it is the only source: an empty one
	// is no master device, whatever sysfs has.
	if err := os.MkdirAll(filepath.Join(udevRunDir, "tags", "master-of-seat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if probe("seat0") {
		t.Error("graphical with udev's master-of-seat index empty")
	}
	// A tagged card with no ID_SEAT is seat0's; one with ID_SEAT=seat1
	// is seat1's.
	mk(udevRunDir, "tags/master-of-seat/c226:0", "")
	if !probe("seat0") {
		t.Error("tagged card without ID_SEAT not on seat0")
	}
	mk(udevRunDir, "data/c226:0", "E:ID_SEAT=seat1\nG:master-of-seat\n")
	if probe("seat0") || !probe("seat1") {
		t.Error("ID_SEAT=seat1 not honoured")
	}
	mk(udevRunDir, "tags/master-of-seat/+drm:card1-HDMI-A-1", "")
	if !probe("seat0") {
		t.Error("second card (seat0) not found")
	}
}

// CanTTY is seat0 with VTs; CanGraphical a master device, latched once
// seen. The properties, the seat file and Varlink say the same.
func TestSeatCaps(t *testing.T) {
	fakeSeatCaps(t, false, false)
	if seatCanTTY("seat0") || seatCanGraphical("seat0") {
		t.Error("headless VT-less seat0 claims a TTY or graphics")
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	spec := m.seatPropsSpec("seat0")[seatIface]
	if spec["CanTTY"].Value != false || spec["CanGraphical"].Value != false {
		t.Errorf("properties CanTTY=%v CanGraphical=%v", spec["CanTTY"].Value, spec["CanGraphical"].Value)
	}
	// CanGraphical may change, so it must signal when it does.
	if spec["CanGraphical"].Emit != prop.EmitTrue {
		t.Error("CanGraphical does not emit PropertiesChanged")
	}

	stateRoot, compatRoot = withTempRoots(t)
	writeCompatSeat("seat0", nil)
	seatFile := func() string {
		b, err := os.ReadFile(filepath.Join(compatRoot, "seats", "seat0"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if s := seatFile(); !strings.Contains(s, "CAN_TTY=0\n") || !strings.Contains(s, "CAN_GRAPHICAL=0\n") {
		t.Errorf("seat file:\n%s", s)
	}

	seatHasVTs = func(id string) bool { return id == "seat0" }
	seatHasMasterDevice = func(string) bool { return true }
	if !seatCanTTY("seat0") || seatCanTTY("seat1") || !seatCanGraphical("seat0") {
		t.Error("probes not followed")
	}
	writeCompatSeat("seat0", nil)
	if s := seatFile(); !strings.Contains(s, "CAN_TTY=1\n") || !strings.Contains(s, "CAN_GRAPHICAL=1\n") {
		t.Errorf("seat file:\n%s", s)
	}
	// Latched: a probe that stops finding the card does not take it back.
	seatHasMasterDevice = func(string) bool { return false }
	if !seatCanGraphical("seat0") {
		t.Error("CanGraphical went back to false")
	}
}

// withTempRoots points the state and compat trees at temporary
// directories for the test.
func withTempRoots(t *testing.T) (string, string) {
	t.Helper()
	origState, origCompat := stateRoot, compatRoot
	t.Cleanup(func() { stateRoot, compatRoot = origState, origCompat })
	s, c := t.TempDir(), t.TempDir()
	for _, d := range []string{filepath.Join(s, "sessions"), filepath.Join(s, "seats"), filepath.Join(c, "seats")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return s, c
}

// A seat whose GPU udev probes after start-up becomes graphical, and
// the seat file says so, without a session having to change anything:
// SDDM and GDM wait for exactly that.
func TestWatchSeatGraphical(t *testing.T) {
	fakeSeatCaps(t, true, false)
	stateRoot, compatRoot = withTempRoots(t)
	origFast := graphicalProbeFast
	graphicalProbeFast = time.Millisecond
	t.Cleanup(func() { graphicalProbeFast = origFast })

	if err := writeJSONAtomic(filepath.Join(stateRoot, "seats", "seat0.json"), Seat{ID: "seat0"}); err != nil {
		t.Fatal(err)
	}
	probes := make(chan struct{}, 100)
	seatHasMasterDevice = func(string) bool {
		probes <- struct{}{}
		return len(probes) > 3 // the card shows up on the fourth look
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	done := make(chan struct{})
	go func() { m.watchSeatGraphical("seat0", nil); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher did not see the card")
	}
	b, err := os.ReadFile(filepath.Join(compatRoot, "seats", "seat0"))
	if err != nil || !strings.Contains(string(b), "CAN_GRAPHICAL=1\n") {
		t.Errorf("seat file not rewritten: %v\n%s", err, b)
	}

	// A seat that never gets one is watched until stop.
	resetGraphicalLatch()
	seatHasMasterDevice = func(string) bool { return false }
	stop := make(chan struct{})
	done = make(chan struct{})
	go func() { m.watchSeatGraphical("seat0", stop); close(done) }()
	time.Sleep(10 * time.Millisecond)
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the watcher did not stop")
	}
}

// A card's uevent has the seat probed at once, not at the next poll, and
// one that arrives during a probe is not missed.
func TestUeventWakesTheGraphicalWatch(t *testing.T) {
	fakeSeatCaps(t, true, false)
	stateRoot, compatRoot = withTempRoots(t)
	origFast := graphicalProbeFast
	graphicalProbeFast = time.Hour
	t.Cleanup(func() { graphicalProbeFast = origFast })
	if err := writeJSONAtomic(filepath.Join(stateRoot, "seats", "seat0.json"), Seat{ID: "seat0"}); err != nil {
		t.Fatal(err)
	}
	m := &manager{inhibitors: newInhibitRegistry()}
	send := ueventPipe(t, m)
	probes := 0
	seatHasMasterDevice = func(string) bool {
		probes++
		if probes == 2 { // the loop's first look: the card comes during it
			seen := masterDeviceSeen.next()
			send(kernelMsg("add", "drm", "MAJOR=226", "MINOR=0"))
			select {
			case <-seen:
			case <-time.After(10 * time.Second):
				t.Error("the card's uevent woke nobody")
				return true // ends the watch
			}
		}
		return probes > 2
	}
	done := make(chan struct{})
	go func() { m.watchSeatGraphical("seat0", nil); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the watcher slept through the card's uevent")
	}
}
