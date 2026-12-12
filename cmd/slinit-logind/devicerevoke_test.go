package main

import (
	"os"
	"syscall"
	"testing"
)

// captureRevokes records the revoke ioctls issued, by descriptor.
func captureRevokes(t *testing.T) map[uintptr]uintptr {
	t.Helper()
	got := map[uintptr]uintptr{}
	prev := revokeIoctl
	revokeIoctl = func(fd, req uintptr) { got[fd] = req }
	t.Cleanup(func() { revokeIoctl = prev })
	return got
}

// heldDevice gives session id a device named path, a descriptor of
// /dev/null, and returns the descriptor's number.
func heldDevice(t *testing.T, id, controller string, key devKey, path string) uintptr {
	t.Helper()
	null := openNull(t)
	fd, err := syscall.Dup(int(null.Fd()))
	null.Close()
	if err != nil {
		t.Fatal(err)
	}
	devicesMu.Lock()
	defer devicesMu.Unlock()
	sd := devices[id]
	if sd == nil {
		sd = &sessionDevices{controlled: true, controller: controller, files: map[devKey]*os.File{}}
		devices[id] = sd
	}
	sd.files[key] = os.NewFile(uintptr(fd), path)
	return uintptr(fd)
}

// The controller holds its own copy of every descriptor it was handed.
// systemd stops a device before it lets go of it (session_device_free:
// session_device_stop, then close), which revokes an input or hidraw
// node for good; here the daemon's copy was only closed, so whoever had
// been the controller kept a keyboard that still read, with nobody
// left to revoke it on a switch: after ReleaseDevice, after
// ReleaseControl, after dropping off the bus, after being displaced by
// a forced TakeControl, after the session ended — through the next
// user's login on the seat.
func TestLettingGoOfAnInputDeviceRevokesIt(t *testing.T) {
	kbd, hid := devKey{13, 64}, devKey{245, 0}
	for name, letGo := range map[string]func(){
		"ReleaseDevice":         func() { releaseDevice("c1", 13, 64); releaseDevice("c1", 245, 0) },
		"ReleaseControl":        func() { releaseControl("c1") },
		"the controller leaves": func() { dropController(":1.10") },
		"a forced TakeControl": func() {
			if _, err := takeControl("c1", ":1.99", true); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			resetDevices()
			t.Cleanup(resetDevices)
			got := captureRevokes(t)
			kfd := heldDevice(t, "c1", ":1.10", kbd, "/dev/input/event-slinit-test")
			hfd := heldDevice(t, "c1", ":1.10", hid, "/dev/hidraw-slinit-test")
			letGo()
			if got[kfd] != eviocRevoke {
				t.Errorf("the input node was let go of without EVIOCREVOKE (ioctls: %v)", got)
			}
			if got[hfd] != hidiocRevoke {
				t.Errorf("the hidraw node was let go of without HIDIOCREVOKE (ioctls: %v)", got)
			}
		})
	}
}
