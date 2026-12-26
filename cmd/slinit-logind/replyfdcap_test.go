package main

import (
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// fillUnsent leaves no room for another descriptor waiting to be sent,
// as a bus that has stopped reading does once enough replies wait.
func fillUnsent(t *testing.T) {
	t.Helper()
	prev := replyFDMax
	replyFDMax = 8
	t.Cleanup(func() { replyFDMax = prev })
	var held []int
	t.Cleanup(func() {
		for _, fd := range held {
			dbusservice.CloseUnsent(fd)
		}
	})
	// All of them this test's own, whatever others wait: one of an earlier
	// test's makes room again as soon as its time is up.
	for range replyFDMax {
		fd, err := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Skipf("no /dev/null: %v", err)
		}
		if err := dbusservice.CloseWhenSent(fd, time.Minute, 0); err != nil {
			t.Fatal(err)
		}
		held = append(held, fd)
	}
}

// With that many replies already waiting on a bus that does not read,
// TakeDevice and Inhibit are refused LimitsExceeded, and take nothing:
// a controller looping TakeDevice and ReleaseDevice behind a stalled
// bus added a descriptor and a waiting goroutine per turn, up to the
// daemon's descriptor limit.
func TestReplyDescriptorsAreBoundedBehindAStalledBus(t *testing.T) {
	const limits = "org.freedesktop.DBus.Error.LimitsExceeded"
	resetDevices()
	defer resetDevices()
	fakeSysDev(t, 13, 64, "input", "event0", "null")
	m := &manager{inhibitors: newInhibitRegistry()}
	fakeBus(t, map[dbus.Sender]uint32{":1.u": 1000})
	fillUnsent(t)

	controls(t, "c1", ":1.ctl")
	if _, _, err := takeDevice("c1", ":1.ctl", 13, 64); err == nil || err.Name != limits {
		t.Errorf("TakeDevice with no room for its reply's descriptor: %v, want %s", err, limits)
	}
	devicesMu.Lock()
	if sd := devices["c1"]; sd != nil && len(sd.files) != 0 {
		t.Errorf("the device was taken all the same: %v", sd.files)
	}
	devicesMu.Unlock()

	if _, err := m.Inhibit(":1.u", dbus.Message{}, "sleep", "w", "y", "delay"); err == nil || err.Name != limits {
		t.Errorf("Inhibit with no room for its reply's descriptor: %v, want %s", err, limits)
	}
	waitUntil(t, 10*time.Second, "the refused lock to be released", func() bool {
		return len(m.inhibitors.list()) == 0
	})
}
