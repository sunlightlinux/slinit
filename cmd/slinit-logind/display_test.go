package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// The session that stands for a user, as systemd's elect_display_compare
// orders them.
func TestDisplaySessionElection(t *testing.T) {
	s := func(id, class, typ string) SessionRecord {
		return SessionRecord{ID: id, UserID: 1000, Class: class, Type: typ}
	}
	for _, c := range []struct {
		name string
		recs []SessionRecord
		want string
	}{
		{"a text login alone", []SessionRecord{s("c1", "user", "tty")}, "c1"},
		{"graphical over an older text one", []SessionRecord{s("c1", "user", "tty"), s("c2", "user", "wayland")}, "c2"},
		{"mir is graphical", []SessionRecord{s("c1", "user", "tty"), s("c2", "user", "mir")}, "c2"},
		{"text over one without a type", []SessionRecord{s("c1", "user", "unspecified"), s("c2", "user", "tty")}, "c2"},
		{"the oldest of equals", []SessionRecord{s("c1", "user", "x11"), s("c2", "user", "wayland")}, "c1"},
		{"the class before the type", []SessionRecord{s("c1", "user-light", "wayland"), s("c2", "user", "tty")}, "c2"},
		{"user-early over a light one", []SessionRecord{s("c1", "user-light", "tty"), s("c2", "user-early", "tty")}, "c2"},
		{"a greeter's user", []SessionRecord{s("c1", "greeter", "wayland")}, "c1"},
		{"nobody sits in front of these", []SessionRecord{s("c1", "background", "x11"), s("c2", "manager", "tty"), s("c3", "user-incomplete", "wayland"), s("c4", "lock-screen", "x11")}, ""},
		{"another user's", []SessionRecord{{ID: "c1", UserID: 1001, Type: "wayland"}}, ""},
	} {
		d, ok := displaySessionIn(c.recs, 1000)
		if d.ID != c.want || ok != (c.want != "") {
			t.Errorf("%s: %q (%v), want %q", c.name, d.ID, ok, c.want)
		}
	}
}

// A compositor started from a text login makes its session graphical with
// SetType: User.Display and the DISPLAY= sd_uid_get_display reads name it
// from then on, until it lets go of control.
func TestUserDisplayFollowsSetType(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c2", UserID: 1000, Type: "tty", TTY: "tty2", Class: "user"})
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Type: "tty", TTY: "pts/0", Class: "user", Remote: true})
	orig := compatRoot
	compatRoot = t.TempDir()
	t.Cleanup(func() { compatRoot = orig })
	if err := os.MkdirAll(filepath.Join(compatRoot, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	props, err := emitTestManager(t, &sink{}).exportProps(userPath(1000), m.userPropsSpec(UserRecord{UID: 1000, Name: "alice"}), nil)
	if err != nil {
		t.Fatal(err)
	}
	m.userProps = map[uint32]*busProps{1000: props}
	check := func(when, want string) {
		t.Helper()
		v, err := props.Get(userIface, "Display")
		if err != nil {
			t.Fatal(err)
		}
		if got := v.Value().(SessionRef); got.ID != want || got.Path != sessionPath(want) {
			t.Errorf("%s: User.Display = %v, want %s", when, got, want)
		}
		b, rerr := os.ReadFile(compatUserFile(1000))
		if rerr != nil {
			t.Fatal(rerr)
		}
		if !strings.Contains(string(b), "\nDISPLAY="+want+"\n") {
			t.Errorf("%s: the user's record lacks DISPLAY=%s:\n%s", when, want, b)
		}
	}
	rewriteCompatAggregates()
	check("two text logins", "c1")
	if err := (&sessionObject{m: m, id: "c2"}).SetType(dbus.Sender(":1.ctl"), "wayland"); err != nil {
		t.Fatal(err)
	}
	check("SetType(wayland)", "c2")
	sessionMu.Lock()
	m.restoreTypeLocked("c2")
	sessionMu.Unlock()
	check("control released", "c1")
}
