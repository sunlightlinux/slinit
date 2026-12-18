package main

import (
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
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
	}{{":1.bob", "user"}, {":1.alice", "greeter"}} {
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
	// Asked again, nothing to change: success, as systemd's shortcut.
	if err := so.SetClass(":1.alice", "user"); err != nil {
		t.Errorf("SetClass(user) on a user session: %v", err)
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

// systemd vets the descriptor before it names the terminal
// (fd_vet_accmode(fd, O_RDWR) in method_set_tty): one not open for both
// reading and writing is refused EACCES, so the caller has to hold the
// terminal as a session on it would, not merely be able to open it one
// way; an O_PATH one, which says nothing of access at all, EBADFD.
func TestSetTTYWantsTheTerminalOpenReadWrite(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "tty", TTY: "tty7"})
	so := &sessionObject{m: m, id: "c1"}
	for name, flags := range map[string]int{
		"read-only":  os.O_RDONLY,
		"write-only": os.O_WRONLY,
		"O_PATH":     unix.O_PATH,
	} {
		fd, err := unix.Open("/dev/ptmx", flags|unix.O_CLOEXEC|unix.O_NOCTTY, 0)
		if err != nil {
			t.Skipf("no /dev/ptmx: %v", err)
		}
		derr := so.SetTTY(":1.ctl", dbus.UnixFD(fd))
		unix.Close(fd)
		want := "org.freedesktop.DBus.Error.AccessDenied"
		if flags == unix.O_PATH {
			want = "System.Error.EBADFD"
		}
		if derr == nil || derr.Name != want {
			t.Errorf("%s descriptor: %v, want %s", name, derr, want)
		}
		if r := readRec(t, "c1"); r.TTY != "tty7" {
			t.Errorf("%s descriptor: tty recorded as %q", name, r.TTY)
		}
	}
	// A directory: EISDIR, fd_vet_accmode's first answer.
	dir, err := unix.Open(t.TempDir(), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	derr := so.SetTTY(":1.ctl", dbus.UnixFD(dir))
	unix.Close(dir)
	if derr == nil || derr.Name != "System.Error.EISDIR" {
		t.Errorf("a directory: %v, want System.Error.EISDIR", derr)
	}
	// Not a terminal: ENOTTY, as ttyname_r answers systemd.
	f, err := os.CreateTemp(t.TempDir(), "notatty")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if derr := so.SetTTY(":1.ctl", dbus.UnixFD(f.Fd())); derr == nil || derr.Name != "System.Error.ENOTTY" {
		t.Errorf("a regular file: %v, want System.Error.ENOTTY", derr)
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

// The setters answer what systemd's do (logind-session-dbus.c), so a
// client that tells the errors apart reads them right: the controller's
// calls refuse anyone else with NotInControl, not AccessDenied; SetClass
// takes root too, answers a session already "user" with success, and
// refuses a bad class with InvalidArgs; the hints and devices are
// refused to a class that has none with NotSupported.
func TestSetterErrorsAreSystemds(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "x11", Class: "user", SeatID: "seat0"})
	so := &sessionObject{m: m, id: "c1"}
	want := func(what string, err *dbus.Error, name string) {
		t.Helper()
		if name == "" {
			if err != nil {
				t.Errorf("%s: %v, want success", what, err)
			}
			return
		}
		if err == nil || err.Name != name {
			t.Errorf("%s: %v, want %s", what, err, name)
		}
	}
	const (
		notInControl = "org.freedesktop.login1.NotInControl"
		invalid      = "org.freedesktop.DBus.Error.InvalidArgs"
		notSupported = "org.freedesktop.DBus.Error.NotSupported"
		denied       = "org.freedesktop.DBus.Error.AccessDenied"
	)
	want("SetType by the owner", so.SetType(":1.alice", "wayland"), notInControl)
	want("SetDisplay by the owner", so.SetDisplay(":1.alice", ":1"), notInControl)
	want("SetTTY by the owner", so.SetTTY(":1.alice", 0), notInControl)
	want("SetClass(user) on a user session", so.SetClass(":1.alice", "user"), "")
	want("SetClass(bogus)", so.SetClass(":1.alice", "bogus"), invalid)
	want("SetClass(greeter)", so.SetClass(":1.alice", "greeter"), invalid)

	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Type: "x11", Class: "greeter", SeatID: "seat0"})
	want("SetClass on a greeter", so.SetClass(":1.alice", "user"), invalid)

	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Class: "user-incomplete"})
	want("SetClass by another user", so.SetClass(":1.bob", "user"), denied)
	want("SetClass by root", so.SetClass(":1.root", "user"), "")
	if r := readRec(t, "c1"); r.Class != "user" {
		t.Errorf("class after root's SetClass = %q", r.Class)
	}

	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Type: "x11", Class: "background", SeatID: "seat0"})
	want("SetLockedHint on a background session", so.SetLockedHint(":1.alice", true), notSupported)
	want("SetIdleHint on a background session", so.SetIdleHint(":1.alice", true), notSupported)
	_, _, err := so.TakeDevice(":1.ctl", 226, 0)
	want("TakeDevice on a background session", err, notSupported)
	want("SetType on a background session", so.SetType(":1.ctl", "wayland"), notSupported)
	// The class first, as systemd: the owner, not in control, is told
	// the class cannot change type, not that it lacks control.
	err = so.SetType(":1.alice", "wayland")
	want("SetType by a non-controller on a background session", err, notSupported)
	if err != nil && (len(err.Body) != 1 || err.Body[0] != "Session class doesn't support changing type.") {
		t.Errorf("SetType on a background session: message %v, want systemd's", err.Body)
	}

	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Type: "x11", Class: "greeter", SeatID: "seat0"})
	want("SetLockedHint on a greeter", so.SetLockedHint(":1.alice", true), notSupported)
	want("SetIdleHint on a greeter", so.SetIdleHint(":1.alice", true), "")
}

// The next compositor can take control the moment the last one's is
// dropped. Its SetType must not be undone by the restore owed to the
// one that left: systemd drops and restores in one step. Here the new
// controller takes control and sets its type in the window between the
// drop and the restore (controlDropped); both may have to wait for the
// restore (TakeControl takes sessionMu, which the drop holds), so they
// run aside and are given a moment to finish.
func TestRestoreDoesNotUndoTheNextController(t *testing.T) {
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
			setDone := make(chan *dbus.Error, 1)
			prev := controlDropped
			controlDropped = func(string) {
				controlDropped = func(string) {}
				go func() {
					if err := so.TakeControl(":1.alice", false); err != nil {
						t.Errorf("the next compositor's TakeControl: %v", err)
					}
					setDone <- so.SetType(":1.alice", "wayland")
				}()
				select {
				case err := <-setDone:
					setDone <- err
				case <-time.After(200 * time.Millisecond):
				}
			}
			t.Cleanup(func() { controlDropped = prev })
			if how == "ReleaseControl" {
				if err := so.ReleaseControl(":1.ctl"); err != nil {
					t.Fatal(err)
				}
			} else {
				m.controllerLeft(":1.ctl")
			}
			if err := <-setDone; err != nil {
				t.Fatalf("the next compositor's SetType: %v", err)
			}
			if r := readRec(t, "c1"); r.Type != "wayland" || !r.TypeChanged || r.OriginalType != "tty" {
				t.Errorf("with the next compositor in control: type %q (changed %v, original %q), want wayland over tty",
					r.Type, r.TypeChanged, r.OriginalType)
			}
			// And its own release still goes back to tty.
			if err := so.ReleaseControl(":1.alice"); err != nil {
				t.Fatal(err)
			}
			if r := readRec(t, "c1"); r.Type != "tty" {
				t.Errorf("after the next compositor let go: %q, want tty", r.Type)
			}
		})
	}
}

// The name the kernel gives a descriptor is that of the mount namespace
// it was opened in. A container's /dev/pts/3 was recorded as the host's,
// another user's terminal perhaps.
func TestSetTTYWantsTheTerminalOfThatName(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "tty", TTY: "tty7"})
	so := &sessionObject{m: m, id: "c1"}
	pt, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Skip("no /dev/ptmx")
	}
	defer pt.Close()
	prev := readFDLink
	t.Cleanup(func() { readFDLink = prev })
	for _, link := range []string{"/dev/null", "/dev/no-such-terminal", "/3"} {
		readFDLink = func(int) (string, error) { return link, nil }
		if derr := so.SetTTY(":1.ctl", dbus.UnixFD(pt.Fd())); derr == nil || derr.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
			t.Errorf("a terminal that is not the %s here: %v, want InvalidArgs", link, derr)
		}
		if r := readRec(t, "c1"); r.TTY != "tty7" {
			t.Errorf("%s: tty recorded as %q", link, r.TTY)
		}
	}
}
