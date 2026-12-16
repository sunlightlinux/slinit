package main

import (
	"errors"
	"fmt"
	"os"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// forgetControl is what a daemon that dies takes with it.
func forgetControl() { resetDevices() }

// owners stands in for the bus daemon.
func owners(t *testing.T, o map[string]nameOwner) {
	t.Helper()
	prev := busNameOwner
	busNameOwner = func(_ *manager, name string) (nameOwner, error) {
		if w, ok := o[name]; ok {
			return w, nil
		}
		return nameOwner{}, errNameGone
	}
	t.Cleanup(func() { busNameOwner = prev })
}

// A daemon that restarts finds the compositor still in control: it can
// take the keyboard plugged in later, and its VT answers to the daemon
// again. Its own new TakeControl is answered success.
func TestControllerSurvivesARestart(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "tty", SeatID: "seat0", VTNr: 4})
	isControllerFn = isController
	resetDevices()
	t.Cleanup(resetDevices)
	owners(t, map[string]nameOwner{":1.ctl": {1000, 77}, ":1.alice": {1000, 78}})
	so := &sessionObject{m: m, id: "c1"}
	if err := so.TakeControl(":1.ctl", false); err != nil {
		t.Fatal(err)
	}
	if err := so.SetType(":1.ctl", "wayland"); err != nil {
		t.Fatal(err)
	}

	forgetControl()
	m.adoptControllers()

	if !isController("c1", ":1.ctl") {
		t.Fatal("the compositor is no longer in control after a restart")
	}
	devicesMu.Lock()
	if vt := devices["c1"].vtnr; vt != 4 {
		t.Errorf("control of VT %d, want the session's 4", vt)
	}
	devicesMu.Unlock()
	if r := readRec(t, "c1"); r.Type != "wayland" {
		t.Errorf("the session's type went back to %q under its compositor", r.Type)
	}
	if err := so.TakeControl(":1.ctl", false); err != nil {
		t.Errorf("TakeControl again by the compositor: %v", err)
	}
	if err := so.TakeControl(":1.alice", false); err == nil {
		t.Error("another compositor was given control beside it")
	}

	// Let go of, it is not found again.
	if err := so.ReleaseControl(":1.ctl"); err != nil {
		t.Fatal(err)
	}
	forgetControl()
	m.adoptControllers()
	if hasController("c1") {
		t.Error("control came back after ReleaseControl")
	}
}

// Control goes back only to the process that had it. Anyone else, or
// nobody, leaves the session free, with the type it was opened with.
func TestOnlyTheSameControllerIsAdopted(t *testing.T) {
	for name, now := range map[string]map[string]nameOwner{
		"gone":            {},
		"another process": {":1.ctl": {1000, 99}},
		"another user":    {":1.ctl": {1001, 77}},
		"not known":       {":1.ctl": {1000, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland", OriginalType: "tty",
				TypeChanged: true, Controller: ":1.ctl", ControllerPIDFDID: 77})
			resetDevices()
			t.Cleanup(resetDevices)
			owners(t, now)
			m.adoptControllers()
			if hasController("c1") {
				t.Error("control was given to someone who did not have it")
			}
			if r := readRec(t, "c1"); r.Type != "tty" || r.Controller != "" {
				t.Errorf("type %q, controller %q; want tty and none", r.Type, r.Controller)
			}
		})
	}
}

// A bus daemon that does not answer says nothing about the controller:
// the record stays as it is, and nobody is in control.
func TestAdoptWithoutAnAnswer(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland", OriginalType: "tty",
		TypeChanged: true, Controller: ":1.ctl", ControllerPIDFDID: 77})
	resetDevices()
	t.Cleanup(resetDevices)
	prev := busNameOwner
	busNameOwner = func(*manager, string) (nameOwner, error) { return nameOwner{}, errors.New("timed out") }
	t.Cleanup(func() { busNameOwner = prev })
	m.adoptControllers()
	if hasController("c1") {
		t.Error("control was given without knowing to whom")
	}
	if r := readRec(t, "c1"); r.Type != "wayland" || r.Controller != ":1.ctl" {
		t.Errorf("the record was changed: type %q, controller %q", r.Type, r.Controller)
	}
}

// The question is put to a real bus daemon: who this test is, and that a
// name nobody has is gone.
func TestBusNameOwner(t *testing.T) {
	conn, err := dbus.Connect(dbustest.PrivateBus(t))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	m := &manager{conn: conn}
	me, err := busNameOwner(m, conn.Names()[0])
	if err != nil {
		t.Fatal(err)
	}
	if want := (nameOwner{uint32(os.Getuid()), pidfdID(uint32(os.Getpid()))}); me != want {
		t.Errorf("owner %+v, want %+v", me, want)
	}
	if _, err := busNameOwner(m, ":1.99999"); !errors.Is(err, errNameGone) {
		t.Errorf("a name nobody has: %v, want errNameGone", err)
	}
}

// The screen's owner reports a lock when it changes; a daemon restarted
// meanwhile must not say the screen is unlocked.
func TestLockedHintSurvivesARestart(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland", Class: "user"})
	so := &sessionObject{m: m, id: "c1"}
	for _, locked := range []bool{true, false} {
		if err := so.SetLockedHint(":1.alice", locked); err != nil {
			t.Fatal(err)
		}
		if got := sessionPropValues(readRec(t, "c1"))["LockedHint"]; fmt.Sprint(got) != fmt.Sprint(locked) {
			t.Errorf("LockedHint after a restart: %v, want %v", got, locked)
		}
	}
}

// A process that cannot be told apart (no pidfs) is never the same one,
// not even for a record that names none either.
func TestNoProcessIDIsNoMatch(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland", Controller: ":1.ctl"})
	resetDevices()
	t.Cleanup(resetDevices)
	owners(t, map[string]nameOwner{":1.ctl": {1000, 0}})
	m.adoptControllers()
	if hasController("c1") {
		t.Error("control was given to a process nobody recognised")
	}
}
