package main

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// heldBy gives session id, on VT vtnr, a controller holding one device.
// The device is /dev/null, which has no master to claim and nothing to
// revoke.
func heldBy(t *testing.T, id, controller string, vtnr uint32, key devKey) {
	t.Helper()
	devicesMu.Lock()
	defer devicesMu.Unlock()
	devices[id] = &sessionDevices{controlled: true, controller: controller, vtnr: vtnr,
		files: map[devKey]*os.File{key: openNull(t)}}
}

// TakeDevice checks that its caller is the controller, then opens the
// device. Control released in between (the session ended, the controller
// died) used to leave the device recorded for a session nobody would
// release again: the daemon's copy of a card kept DRM master, and no
// later compositor could have it.
func TestTakeDeviceAfterControlIsGone(t *testing.T) {
	fakeSysDev(t, 1, 3, "hidraw", "hidraw0", "null")
	resetDevices()
	t.Cleanup(resetDevices)
	const notInControl = "org.freedesktop.login1.NotInControl"

	if _, _, err := takeDevice("c1", ":1.10", 1, 3); err == nil || err.Name != notInControl {
		t.Errorf("TakeDevice with nobody in control: %v, want NotInControl", err)
	}
	devicesMu.Lock()
	if sd := devices["c1"]; sd != nil {
		t.Errorf("the device is held for a session without a controller: %+v", sd)
	}
	devicesMu.Unlock()

	// Displaced meanwhile: the device is not the new controller's either.
	controls(t, "c1", ":1.99")
	if _, _, err := takeDevice("c1", ":1.10", 1, 3); err == nil || err.Name != notInControl {
		t.Errorf("TakeDevice by a displaced controller: %v, want NotInControl", err)
	}
	if err := releaseDevice("c1", ":1.10", 1, 3); err == nil || err.Name != notInControl {
		t.Errorf("ReleaseDevice by a displaced controller: %v, want NotInControl", err)
	}
	devicesMu.Lock()
	defer devicesMu.Unlock()
	if n := len(devices["c1"].files); n != 0 {
		t.Errorf("%d device(s) recorded for the new controller", n)
	}
}

// Control and the session's VT are recorded in one step: a TakeDevice
// sent right behind TakeControl by a session in the background must find
// both, or it is handed the keyboard of whoever is in front.
func TestTakeControlKnowsTheVTAtOnce(t *testing.T) {
	fakeSysDev(t, 1, 3, "hidraw", "hidraw0", "null")
	resetDevices()
	t.Cleanup(resetDevices)
	setVT(t, 3)
	if err := takeControl("c2", ":1.20", 4, false); err != nil {
		t.Fatal(err)
	}
	// attachVT has not run yet.
	if _, inactive, err := takeDevice("c2", ":1.20", 1, 3); err != nil || !inactive {
		t.Errorf("a background session's device: inactive=%v err=%v, want inactive", inactive, err)
	}
}

// Away from the session's VT and back before the watcher read anything:
// it reads the VT it knew. leaveVT has paused the devices, so they have
// to be resumed all the same.
func TestSwitchAwayAndBackResumes(t *testing.T) {
	resetDevices()
	t.Cleanup(resetDevices)
	notes := captureNotes(t)
	setVT(t, 3)
	heldBy(t, "c1", ":1.10", 3, devKey{226, 0})
	devicesMu.Lock()
	queueDevNotesLocked(pauseDevicesLocked("c1", devices["c1"])) // leaveVT
	devicesMu.Unlock()

	(&manager{}).foregroundVTSeen(3)

	if len(*notes) != 2 || (*notes)[0].member != "PauseDevice" || (*notes)[1].member != "ResumeDevice" {
		t.Fatalf("notes %+v, want PauseDevice then ResumeDevice", *notes)
	}
	devicesMu.Lock()
	defer devicesMu.Unlock()
	if len(devices["c1"].paused) != 0 {
		t.Error("the session in front was left paused")
	}
}

// A pass for a VT that is no longer in front does nothing: the switch
// that made it stale wakes the watcher again, and resuming the session
// just paused would take the card from the one arriving.
func TestStaleVTPassResumesNothing(t *testing.T) {
	resetDevices()
	t.Cleanup(resetDevices)
	notes := captureNotes(t)
	setVT(t, 3)
	prevRead, prevHandling := readForegroundVT, vtHandling
	t.Cleanup(func() { readForegroundVT, vtHandling = prevRead, prevHandling })
	front := uint32(4)
	readForegroundVT, vtHandling = func() (uint32, bool) { return front, true }, true
	heldBy(t, "c1", ":1.10", 3, devKey{226, 0})
	devicesMu.Lock()
	pauseDevicesLocked("c1", devices["c1"])
	devicesMu.Unlock()

	(&manager{}).syncDevicesToVT()
	if len(*notes) != 0 {
		t.Errorf("resumed a session that is no longer in front: %+v", *notes)
	}
	front = 3
	(&manager{}).syncDevicesToVT()
	if len(*notes) != 1 {
		t.Errorf("notes %+v, want the resume", *notes)
	}
}

// A card has one DRM master: the session leaving is paused before the
// one arriving is resumed. The sessions were gone over in map order.
func TestPausesComeBeforeResumes(t *testing.T) {
	for range 30 {
		resetDevices()
		notes := captureNotes(t)
		setVT(t, 4)
		for i := range 4 {
			heldBy(t, fmt.Sprintf("c%d", i), ":1.1", 3, devKey{226, uint32(i)})
		}
		heldBy(t, "c9", ":1.9", 4, devKey{226, 9})
		devicesMu.Lock()
		pauseDevicesLocked("c9", devices["c9"])
		devicesMu.Unlock()
		(&manager{}).syncDevicesToVT()
		if n := len(*notes); n != 5 || (*notes)[n-1].member != "ResumeDevice" {
			t.Fatalf("notes %+v, want four PauseDevice, then ResumeDevice", *notes)
		}
	}
	resetDevices()
}

// Two sessions can share the VT being left (a greeter and the session
// started from it); both are paused. The VT is a plain file here, so the
// release fails and both get their devices back.
func TestLeaveVTPausesEverySessionOnIt(t *testing.T) {
	resetDevices()
	t.Cleanup(resetDevices)
	notes := captureNotes(t)
	prev := readForegroundVT
	readForegroundVT = func() (uint32, bool) { return 3, true }
	t.Cleanup(func() { readForegroundVT = prev })
	for i, id := range []string{"c1", "c2"} {
		heldBy(t, id, ":1.1", 3, devKey{226, uint32(i)})
		devicesMu.Lock()
		devices[id].vt = heldVT{f: openNull(t)}
		devicesMu.Unlock()
	}
	(&manager{}).leaveVT()
	got := map[string]string{}
	for _, n := range *notes {
		got[n.session] += n.member + " "
	}
	for _, id := range []string{"c1", "c2"} {
		if got[id] != "PauseDevice ResumeDevice " {
			t.Errorf("%s was told %q, want PauseDevice, then ResumeDevice as the switch failed", id, got[id])
		}
	}
}

// The kernel switches the VT while it answers the release, and drawing a
// text console takes it a quarter of a second on a laptop's panel. The
// compositor has lost its card by then and has to have heard, or it goes
// on drawing and is refused.
func TestPauseIsSentBeforeTheVTHasSwitched(t *testing.T) {
	resetDevices()
	(&fakeVT{}).install(t)
	setVT(t, 4)
	heldBy(t, "c1", ":1.10", 4, devKey{226, 0})
	heldBy(t, "c2", ":1.10", 4, devKey{226, 1})
	devicesMu.Lock()
	devices["c1"].vt = heldVT{f: openNull(t)}
	devices["c2"].vt = heldVT{f: openNull(t)}
	devicesMu.Unlock()

	told := make(chan string, 4)
	prev := sendDevNoteFunc
	sendDevNoteFunc = func(_ *manager, n devNote) error { told <- n.member; return nil }
	t.Cleanup(func() { sendDevNoteFunc = prev })
	prevInt := ioctlInt
	ioctlInt = func(f *os.File, req, arg uintptr) error {
		if req != vtRelDisp {
			return prevInt(f, req, arg)
		}
		for i := range 2 { // still switching
			select {
			case member := <-told:
				if member != "PauseDevice" {
					t.Errorf("the controller was told %s", member)
				}
			case <-time.After(5 * time.Second):
				t.Errorf("%d of 2 devices' PauseDevice sent while the VT was being switched", i)
				return nil
			}
		}
		return nil
	}
	(&manager{}).leaveVT()
	waitUntil(t, 10*time.Second, "the sender to finish", func() bool {
		devNotesMu.Lock()
		defer devNotesMu.Unlock()
		return !devNotesSending
	})
}

// Behind a bus that does not read, a VT switch goes on, the notes keep
// their order, and what waits stays bounded however often someone
// switches.
func TestDevNotesWaitInOrderBehindAStalledBus(t *testing.T) {
	resetDevices()
	t.Cleanup(resetDevices)
	setVT(t, 3)
	heldBy(t, "c1", ":1.10", 3, devKey{226, 0})

	stalled, reached := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var sent []string
	prev := sendDevNoteFunc
	sendDevNoteFunc = func(_ *manager, n devNote) error {
		once.Do(func() { close(reached) })
		<-stalled
		if n.fd != nil {
			if _, err := n.fd.Stat(); err != nil {
				t.Errorf("a descriptor was closed before it was sent: %v", err)
			}
		}
		mu.Lock()
		sent = append(sent, n.member)
		mu.Unlock()
		return nil
	}
	t.Cleanup(func() { sendDevNoteFunc = prev })

	m := &manager{}
	currentVT.Store(4)
	m.syncDevicesToVT() // returns although nothing can be sent
	<-reached
	var dropped []*os.File
	for range 10 {
		currentVT.Store(3)
		m.syncDevicesToVT()
		devNotesMu.Lock()
		dropped = append(dropped, devNotes[len(devNotes)-1].fd)
		if n := len(devNotes); n > devNotesKeep {
			t.Errorf("%d notes wait for one device, want at most %d", n, devNotesKeep)
		}
		devNotesMu.Unlock()
		currentVT.Store(4)
		m.syncDevicesToVT()
	}
	for i, f := range dropped[:len(dropped)-1] {
		if _, err := f.Stat(); err == nil {
			t.Errorf("the descriptor of dropped resume %d was kept open", i)
		}
	}
	close(stalled)
	waitUntil(t, 10*time.Second, "the notes to be sent", func() bool {
		devNotesMu.Lock()
		defer devNotesMu.Unlock()
		return !devNotesSending
	})
	mu.Lock()
	defer mu.Unlock()
	if want := "[PauseDevice ResumeDevice PauseDevice]"; fmt.Sprint(sent) != want {
		t.Errorf("sent %v, want %s", sent, want)
	}
}

// A caller that leaves the bus before its TakeControl is done is not
// heard leaving, and kept the session taken for good.
func TestTakeControlByACallerThatLeft(t *testing.T) {
	m := usersBus(t)
	resetDevices()
	t.Cleanup(resetDevices)
	if err := writeJSONAtomic(sessionFile("c1"), SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0"}); err != nil {
		t.Fatal(err)
	}
	prev := busNameOwner
	t.Cleanup(func() { busNameOwner = prev })
	gone := true
	busNameOwner = func(*manager, string, time.Duration) (nameOwner, error) {
		if gone {
			return nameOwner{}, errNameGone
		}
		return nameOwner{}, nil
	}

	so := &sessionObject{m: m, id: "c1"}
	if err := so.TakeControl(dbus.Sender(alice), false); err == nil {
		t.Error("TakeControl succeeded for a caller that has left")
	}
	if isController("c1", string(alice)) {
		t.Error("the session is still taken by a caller that has left")
	}
	gone = false
	if err := so.TakeControl(dbus.Sender(alice), false); err != nil {
		t.Errorf("TakeControl by a live caller: %v", err)
	}
}
