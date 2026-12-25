package main

import (
	"os"
	"path/filepath"
	"sync"
	"time"
)

// A seat's CanTTY and CanGraphical, as systemd-logind decides them
// (logind-seat.c): CanTTY is seat_has_vts — seat0 on a machine with
// virtual terminals — and CanGraphical is seat_has_master_device — a
// device udev tagged master-of-seat (a DRM card; with nomodeset a
// framebuffer or a driverless display controller; 71-slinit-seat.rules
// and elogind's 71-seat.rules) is on the seat.
//
// Both were a constant true, on the bus, over Varlink and in
// /run/systemd/seats/, so a display manager on a headless server or a
// VT-less kernel was told it could start a greeter there.
//
// CanGraphical can turn true after start-up: slinit-logind may start
// before udev has probed the GPU. Display managers wait for it — SDDM
// does not start a seat until its CanGraphical is true, and GDM watches
// the seat file — so a seat that is not graphical yet is re-probed
// (watchSeatGraphical) until it is, at once when a uevent names a card
// (hotplug.go) and every so often besides, and then announced: the property
// changes with PropertiesChanged and the seat file is rewritten. Once
// true it stays true; systemd drops it when the last master device is
// removed, which unplugging the only GPU of a running seat does not do
// in practice, and a greeter that saw it go false would stop.

// sysClassDir is where the fallback looks without udev's database
// (udevRunDir, uaccess.go). A variable for the tests.
var sysClassDir = "/sys/class"

// seatHasMasterDevice reports whether a master-of-seat device is on the
// seat. With udev's database, the tagged devices whose ID_SEAT is the
// seat (none set: seat0), read as uaccess.go reads it. Without one — no
// udev, or no rules that tag master-of-seat — a DRM card or a
// framebuffer in sysfs makes seat0 graphical, what the rules would have
// tagged. A variable for the tests.
var seatHasMasterDevice = func(id string) bool {
	entries, err := os.ReadDir(filepath.Join(udevRunDir, "tags", "master-of-seat"))
	if err == nil {
		for _, e := range entries {
			if readDeviceDB(e.Name()).seat == id {
				return true
			}
		}
		return false
	}
	if id != "seat0" {
		return false
	}
	for _, pattern := range []string{"drm/card[0-9]*", "graphics/fb[0-9]*"} {
		if m, _ := filepath.Glob(filepath.Join(sysClassDir, pattern)); len(m) > 0 {
			return true
		}
	}
	return false
}

// seatCanTTY is seat_can_tty.
func seatCanTTY(id string) bool { return seatHasVTs(id) }

// graphicalSeats latches the seats seen graphical.
var graphicalSeats struct {
	sync.Mutex
	m map[string]bool
}

// seatCanGraphical is seat_can_graphical, latched true once seen.
func seatCanGraphical(id string) bool {
	graphicalSeats.Lock()
	defer graphicalSeats.Unlock()
	if graphicalSeats.m[id] {
		return true
	}
	if !seatHasMasterDevice(id) {
		return false
	}
	if graphicalSeats.m == nil {
		graphicalSeats.m = map[string]bool{}
	}
	graphicalSeats.m[id] = true
	return true
}

// graphicalProbeEvery is how often a seat not yet graphical is probed:
// often for the first minute, while udev is still probing the boot's
// devices, then rarely, for a GPU whose driver loads late or a headless
// machine that stays as it is. Variables for the tests.
var (
	graphicalProbeFast    = time.Second
	graphicalProbeSlow    = 10 * time.Second
	graphicalProbeFastFor = time.Minute
)

// masterDeviceSeen wakes it when a device that may make a seat graphical
// has appeared.
var masterDeviceSeen wakeup

// watchSeatGraphical re-probes a seat that is not graphical until it
// is, then announces it. It returns at once for a seat already
// graphical, and when stop closes.
func (m *manager) watchSeatGraphical(id string, stop <-chan struct{}) {
	if seatCanGraphical(id) {
		return // announced as graphical from the start
	}
	start := time.Now()
	for {
		// Before the probe, so that a card seen right after it is not
		// missed.
		seen := masterDeviceSeen.next()
		if seatCanGraphical(id) {
			break
		}
		every := graphicalProbeFast
		if time.Since(start) > graphicalProbeFastFor {
			every = graphicalProbeSlow
			if m.ueventsLive.Load() { // which tell of a card
				every = max(every, rescanListening)
			}
		}
		select {
		case <-stop:
			return
		case <-seen:
		case <-time.After(every):
		}
	}
	m.dbgf("seat %s: a master device appeared, CanGraphical is now true", id)
	sessionMu.Lock()
	rewriteCompatAggregates()
	sessionMu.Unlock()
	m.mu.RLock()
	props := m.seatProps[id]
	m.mu.RUnlock()
	if props != nil {
		setPropIfChanged(props, seatIface, "CanGraphical", true)
	}
}
