package main

import (
	"reflect"
	"testing"

	"github.com/godbus/dbus/v5"
)

// systemd tells the controller PauseDevice(major, minor, "gone") for a
// device that leaves its session while it is the controller
// (session_device_free: session_device_notify(sd, SESSION_DEVICE_RELEASE)):
// on its own ReleaseDevice, and for every device it held when a forced
// TakeControl displaces it. Nothing was sent, so a displaced compositor
// went on believing it held the seat's devices.
func TestReleaseDeviceTellsTheControllerGone(t *testing.T) {
	resetDevices()
	t.Cleanup(resetDevices)
	captureRevokes(t)
	notes := captureNotes(t)
	heldDevice(t, "c1", ":1.10", devKey{13, 64}, "/dev/input/event-slinit-test")
	so := &sessionObject{m: &manager{}, id: "c1"}
	if err := so.PauseDeviceComplete(":1.10", 13, 64); err != nil {
		t.Errorf("PauseDeviceComplete of a held device: %v", err)
	}
	if err := so.ReleaseDevice(":1.10", 13, 64); err != nil {
		t.Fatal(err)
	}
	want := []devNote{{session: "c1", controller: ":1.10", member: "PauseDevice", key: devKey{13, 64}, how: "gone"}}
	if !reflect.DeepEqual(*notes, want) {
		t.Fatalf("notes after ReleaseDevice: %+v, want %+v", *notes, want)
	}
	if body := devNoteMessage((*notes)[0]).Body; !reflect.DeepEqual(body, []any{uint32(13), uint32(64), "gone"}) {
		t.Errorf("signal body %v", body)
	}
	// A device the session does not hold, the one just released and one
	// it never had: an error, as in systemd, and nothing to tell.
	*notes = nil
	for _, minor := range []uint32{64, 65} {
		for what, call := range map[string]func(dbus.Sender, uint32, uint32) *dbus.Error{
			"ReleaseDevice": so.ReleaseDevice, "PauseDeviceComplete": so.PauseDeviceComplete,
		} {
			if err := call(":1.10", 13, minor); err == nil || err.Name != "org.freedesktop.login1.DeviceNotTaken" {
				t.Errorf("%s 13:%d, not held: %v, want DeviceNotTaken", what, minor, err)
			}
			if err := call(":1.11", 13, minor); err == nil || err.Name != "org.freedesktop.login1.NotInControl" {
				t.Errorf("%s from another: %v, want NotInControl", what, err)
			}
		}
	}
	if len(*notes) != 0 {
		t.Errorf("notes for a device not held: %+v", *notes)
	}
}

func TestForcedTakeControlTellsTheOldControllerGone(t *testing.T) {
	resetDevices()
	t.Cleanup(resetDevices)
	captureRevokes(t)
	heldDevice(t, "c1", ":1.10", devKey{13, 64}, "/dev/input/event-slinit-test")
	notes := captureNotes(t)
	if err := takeControl("c1", ":1.99", 0, true); err != nil {
		t.Fatal(err)
	}
	(&manager{}).sendDevNotes()
	want := []devNote{{session: "c1", controller: ":1.10", member: "PauseDevice", key: devKey{13, 64}, how: "gone"}}
	if !reflect.DeepEqual(*notes, want) {
		t.Errorf("notes after a forced TakeControl: %+v, want %+v", *notes, want)
	}

	// Releasing control, or leaving the bus, tells nobody: the
	// controller is the one going (session_release_controller with
	// notify=false).
	*notes = nil
	heldDevice(t, "c1", ":1.99", devKey{13, 65}, "/dev/input/event-slinit-test2")
	releaseControl("c1")
	heldDevice(t, "c2", ":1.50", devKey{13, 66}, "/dev/input/event-slinit-test3")
	dropController(":1.50")
	(&manager{}).sendDevNotes()
	if len(*notes) != 0 {
		t.Errorf("notes after ReleaseControl and a controller leaving: %+v", *notes)
	}
}
