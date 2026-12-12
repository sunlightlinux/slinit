package main

import (
	"os"
	"reflect"
	"testing"

	"github.com/godbus/dbus/v5"
)

// The self/auto paths must answer every method a session object does:
// gnome-settings-daemon calls SetBrightness on .../session/auto, and an
// alias missing it answers UnknownMethod while the real path works.
func TestAliasCarriesEveryMethod(t *testing.T) {
	alias := reflect.TypeOf(&sessionAlias{})
	so := reflect.TypeOf(&sessionObject{})
	for i := 0; i < so.NumMethod(); i++ {
		name := so.Method(i).Name
		am, ok := alias.MethodByName(name)
		if !ok {
			t.Errorf("session alias lacks %s", name)
			continue
		}
		if am.Type.NumIn() != so.Method(i).Type.NumIn() {
			t.Errorf("session alias %s takes %d arguments, the session object %d",
				name, am.Type.NumIn(), so.Method(i).Type.NumIn())
		}
	}
}

// setterWorld: session c1 of uid 1000, with :1.ctl as its controller.
func setterWorld(t *testing.T, rec SessionRecord) *manager {
	t.Helper()
	idleWorld(t)
	putSession(t, rec)
	fakeBus(t, map[dbus.Sender]uint32{":1.ctl": 1000, ":1.alice": 1000, ":1.bob": 1001, ":1.root": 0})
	prev := isControllerFn
	isControllerFn = func(id, sender string) bool { return id == rec.ID && sender == ":1.ctl" }
	t.Cleanup(func() { isControllerFn = prev })
	m := &manager{inhibitors: newInhibitRegistry()}
	t.Cleanup(func() { m.userMgrs.inflight.Wait() }) // SetClass's start
	return m
}

func readRec(t *testing.T, id string) SessionRecord {
	t.Helper()
	var r SessionRecord
	if !readJSON(sessionFile(id), &r) {
		t.Fatal("no record")
	}
	return r
}

func TestSetType(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "tty", TTY: "tty2"})
	so := &sessionObject{m: m, id: "c1"}
	if err := so.SetType(":1.alice", "wayland"); err == nil {
		t.Error("the owner, not in control, set the type")
	}
	if err := so.SetType(":1.ctl", "graphical"); err == nil {
		t.Error("an unknown type was accepted")
	}
	if err := so.SetType(":1.ctl", "wayland"); err != nil {
		t.Fatal(err)
	}
	if r := readRec(t, "c1"); r.Type != "wayland" {
		t.Errorf("type = %q", r.Type)
	}
	// Now graphical: it may report idleness.
	if err := so.SetIdleHint(":1.alice", true); err != nil {
		t.Errorf("SetIdleHint after SetType(wayland): %v", err)
	}
}

func TestSetClass(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Class: "user-incomplete"})
	so := &sessionObject{m: m, id: "c1"}
	for _, c := range []struct {
		sender dbus.Sender
		class  string
	}{{":1.bob", "user"}, {":1.root", "user"}, {":1.alice", "greeter"}} {
		if err := so.SetClass(c.sender, c.class); err == nil {
			t.Errorf("SetClass(%s) from %s allowed", c.class, c.sender)
		}
	}
	if err := so.SetClass(":1.alice", "user"); err != nil {
		t.Fatal(err)
	}
	if r := readRec(t, "c1"); r.Class != "user" {
		t.Errorf("class = %q", r.Class)
	}
	if err := so.SetClass(":1.alice", "user"); err == nil {
		t.Error("a user session changed class again")
	}
}

func TestSetDisplay(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "x11"})
	so := &sessionObject{m: m, id: "c1"}
	if err := so.SetDisplay(":1.alice", ":1"); err == nil {
		t.Error("not the controller, allowed")
	}
	if err := so.SetDisplay(":1.ctl", ":1"); err != nil {
		t.Fatal(err)
	}
	if r := readRec(t, "c1"); r.Display != ":1" {
		t.Errorf("display = %q", r.Display)
	}
	m2 := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "tty"})
	if err := (&sessionObject{m: m2, id: "c1"}).SetDisplay(":1.ctl", ":1"); err == nil {
		t.Error("display set on a text session")
	}
}

func TestSetTTY(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "tty"})
	so := &sessionObject{m: m, id: "c1"}
	f, err := os.CreateTemp(t.TempDir(), "notatty")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := so.SetTTY(":1.ctl", dbus.UnixFD(f.Fd())); err == nil {
		t.Error("a regular file was taken for a TTY")
	}
	pt, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skip("no /dev/ptmx")
	}
	defer pt.Close()
	if err := so.SetTTY(":1.alice", dbus.UnixFD(pt.Fd())); err == nil {
		t.Error("not the controller, allowed")
	}
	if err := so.SetTTY(":1.ctl", dbus.UnixFD(pt.Fd())); err != nil {
		t.Fatal(err)
	}
	// Named as systemd names it: the device path without /dev/.
	if r := readRec(t, "c1"); r.TTY != "ptmx" {
		t.Errorf("tty recorded as %q, want ptmx", r.TTY)
	}
}

// A text login that starts a compositor is a tty session again once the
// compositor lets go, whether it releases control or leaves the bus: in
// systemd, session_drop_controller sets the type back to the one the
// session was opened with. It stayed "wayland" here, and with it the
// compositor's last idle hint, which an IdleAction then acted on while
// the user typed at the console.
func TestReleasingControlRestoresTheType(t *testing.T) {
	for _, how := range []string{"ReleaseControl", "left the bus"} {
		t.Run(how, func(t *testing.T) {
			m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "tty", TTY: "tty2"})
			isControllerFn = isController
			resetDevices()
			t.Cleanup(resetDevices)
			so := &sessionObject{m: m, id: "c1"}
			if err := so.TakeControl(":1.ctl", false); err != nil {
				t.Fatal(err)
			}
			if err := so.SetType(":1.ctl", "wayland"); err != nil {
				t.Fatal(err)
			}
			if err := so.SetType(":1.ctl", "x11"); err != nil {
				t.Fatal(err)
			}
			if how == "ReleaseControl" {
				if err := so.ReleaseControl(":1.ctl"); err != nil {
					t.Fatal(err)
				}
			} else {
				m.controllerLeft(":1.ctl")
			}
			if r := readRec(t, "c1"); r.Type != "tty" {
				t.Errorf("type after the controller let go = %q, want tty", r.Type)
			}
			// The next compositor starts from the original type again.
			if err := so.TakeControl(":1.alice", false); err != nil {
				t.Fatal(err)
			}
			if err := so.SetType(":1.alice", "wayland"); err != nil {
				t.Fatal(err)
			}
			if err := so.ReleaseControl(":1.alice"); err != nil {
				t.Fatal(err)
			}
			if r := readRec(t, "c1"); r.Type != "tty" {
				t.Errorf("type after a second compositor = %q, want tty", r.Type)
			}
		})
	}
}

// A session opened graphical and never re-typed keeps its type.
func TestReleasingControlKeepsAnUnchangedType(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland", SeatID: "seat0"})
	isControllerFn = isController
	resetDevices()
	t.Cleanup(resetDevices)
	so := &sessionObject{m: m, id: "c1"}
	if err := so.TakeControl(":1.ctl", false); err != nil {
		t.Fatal(err)
	}
	if err := so.ReleaseControl(":1.ctl"); err != nil {
		t.Fatal(err)
	}
	if r := readRec(t, "c1"); r.Type != "wayland" {
		t.Errorf("type = %q, want wayland", r.Type)
	}
}
