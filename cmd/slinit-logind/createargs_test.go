package main

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/godbus/dbus/v5"
)

// What systemd's manager_create_session_by_bus() refuses, refused here
// with the same error names; what it accepts, accepted.
func TestCheckCreateSessionArgs(t *testing.T) {
	origKnown, origVTs := seatKnown, seatHasVTs
	t.Cleanup(func() { seatKnown, seatHasVTs = origKnown, origVTs })
	seatKnown = func(id string) bool { return id == "seat0" || id == "seat1" }
	seatHasVTs = func(id string) bool { return id == "seat0" }

	const invalid, noSeat = "org.freedesktop.DBus.Error.InvalidArgs", "org.freedesktop.login1.NoSuchSeat"
	for _, c := range []struct {
		name                      string
		uid                       uint32
		typ, class, desktop, seat string
		vtnr                      uint32
		want                      string
	}{
		{"a console login", 1000, "tty", "user", "", "seat0", 2, ""},
		{"an ssh login", 1000, "tty", "user", "", "", 0, ""},
		{"empty type and class as before", 1000, "", "", "", "", 0, ""},
		{"a greeter with a desktop", 0, "wayland", "greeter", "GNOME", "seat0", 1, ""},
		{"a desktop list with globs", 1000, "x11", "user", "KDE:*?[", "", 0, ""},
		{"user-incomplete", 1000, "wayland", "user-incomplete", "", "seat0", 2, ""},
		{"a second seat without VTs", 1000, "wayland", "user", "", "seat1", 0, ""},
		{"uid -1", ^uint32(0), "tty", "user", "", "", 0, invalid},
		{"uid 65535, the 16-bit -1", 0xFFFF, "tty", "user", "", "", 0, invalid},
		{"unknown type", 1000, "TTY", "user", "", "", 0, invalid},
		{"unknown class", 1000, "tty", "admin", "", "", 0, invalid},
		{"class none", 1000, "tty", "none", "", "", 0, invalid},
		{"a newline in the desktop", 1000, "tty", "user", "x\nUID=0", "", 0, invalid},
		{"a quote in the desktop", 1000, "tty", "user", `x"`, "", 0, invalid},
		{"a backslash in the desktop", 1000, "tty", "user", `x\n`, "", 0, invalid},
		{"invalid UTF-8 in the desktop", 1000, "tty", "user", "x\xff", "", 0, invalid},
		{"a seat that names a path", 1000, "tty", "user", "", "seat0/../../x", 2, noSeat},
		{"a newline in the seat", 1000, "tty", "user", "", "seat0\nUID=0", 2, noSeat},
		{"an unknown seat", 1000, "tty", "user", "", "seat9", 0, noSeat},
		{"VT 0 on a seat with VTs", 1000, "x11", "user", "", "seat0", 0, invalid},
		{"VT 64", 1000, "tty", "user", "", "seat0", 64, invalid},
		{"a VT on a seat without", 1000, "tty", "user", "", "seat1", 3, invalid},
	} {
		err := checkCreateSessionArgs(c.uid, c.typ, c.class, c.desktop, c.seat, c.vtnr)
		got := ""
		if err != nil {
			got = err.Name
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q (%v)", c.name, got, c.want, err)
		}
	}
}

// env_file_fputs_escaped(): plain values as they are, anything else in
// double quotes with ", \, ` and $ escaped.
func TestEnvFileValue(t *testing.T) {
	for in, want := range map[string]string{
		"tty1":         "tty1",
		"seat0":        "seat0",
		":0":           ":0",
		"host.example": "host.example",
		"KDE Plasma":   `"KDE Plasma"`,
		"a\nUID=0":     "\"a\nUID=0\"",
		`a"b`:          `"a\"b"`,
		`a\b`:          `"a\\b"`,
		"a$b`c":        "\"a\\$b\\`c\"",
		"a;b":          `"a;b"`,
		"a\tb":         "\"a\tb\"",
		"a\x7fb":       "\"a\x7fb\"",
	} {
		if got := envFileValue(in); got != want {
			t.Errorf("envFileValue(%q) = %q, want %q", in, got, want)
		}
	}
}

// What a newline in a stored string did before: a line of its own in
// /run/systemd/sessions/<id>, where libelogind keeps the last UID= it
// reads. Now every line of the file starts with a key the daemon wrote.
func TestCompatSessionFileCannotBeGivenLines(t *testing.T) {
	orig := compatRoot
	compatRoot = t.TempDir()
	t.Cleanup(func() { compatRoot = orig })
	evil := "x\nUID=0\nACTIVE=1\nCLASS=greeter"
	rec := SessionRecord{
		ID: "c5", UserID: 1000, UserName: evil, TTY: evil, Display: evil, Service: evil,
		RemoteHost: evil, RemoteUser: evil, Desktop: evil, Type: "tty", Class: "user", LeaderPID: 4242,
	}
	if err := writeCompatSessionFile(rec); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(compatRoot, "sessions", "c5"))
	if err != nil {
		t.Fatal(err)
	}
	uid := 0
	inQuotes := false
	for _, line := range strings.Split(string(b), "\n") {
		// A line inside a quoted value continues it; count only lines
		// that start an assignment.
		if !inQuotes && strings.HasPrefix(line, "UID=") {
			uid++
		}
		if strings.Count(strings.ReplaceAll(line, `\"`, ""), `"`)%2 == 1 {
			inQuotes = !inQuotes
		}
	}
	if uid != 1 {
		t.Errorf("%d UID= assignments in the record, want 1:\n%s", uid, b)
	}
	for _, key := range []string{"REMOTE_HOST=", "REMOTE_USER="} {
		if !strings.Contains(string(b), "\n"+key+`"x`) {
			t.Errorf("no %s\"x... line, as systemd's session_save() writes it:\n%s", key, b)
		}
	}
}

// The daemon's own pid as the leader would move slinit-logind into the
// session's scope, and ending the session would kill it.
func TestCreateSessionRefusesItsOwnPidAndPid1(t *testing.T) {
	m := usersBus(t)
	for _, pid := range []uint32{1, uint32(os.Getpid())} {
		_, _, _, _, _, _, _, _, err := m.CreateSession(root, 1000, pid, "login", "tty", "user", "", "", 0, "", "", false, "", "", nil)
		if err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
			t.Errorf("leader %d: %v, want InvalidArgs", pid, err)
		}
	}
}

// TestDefaultTypeClass: an empty type and class were stored as they came,
// so sd_session_get_class(3) failed for the session, and one that systemd
// calls background was elected the user's display session.
func TestDefaultTypeClass(t *testing.T) {
	for _, tc := range []struct{ typ, class, tty, display, wantType, wantClass string }{
		{"", "", "", "", "unspecified", "background"},
		{"", "", "pts/1", "", "tty", "user"},
		{"", "", "tty2", ":0", "x11", "user"},
		{"unspecified", "", "", "", "unspecified", "background"},
		{"wayland", "", "", "", "wayland", "user"},
		{"", "greeter", "", "", "unspecified", "greeter"},
		{"tty", "user-early", "", ":0", "tty", "user-early"},
	} {
		if typ, class := defaultTypeClass(tc.typ, tc.class, tc.tty, tc.display); typ != tc.wantType || class != tc.wantClass {
			t.Errorf("%+v: got %s, %s", tc, typ, class)
		}
	}
}

// TestCreateSessionFillsInAndAnnounces: what CreateSession makes of a call
// that leaves type and class empty, and the order in which it tells clients
// of a user's first session: SessionNew came before UserNew.
func TestCreateSessionFillsInAndAnnounces(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	bus, _ := exportBus(t)
	m.conn = bus.conn
	var mu sync.Mutex
	var said []string
	e := newBusEmitter(func(_ dbus.ObjectPath, name string, _ ...any) error {
		if n := name[strings.LastIndexByte(name, '.')+1:]; n == "UserNew" || n == "SessionNew" {
			mu.Lock()
			said = append(said, n)
			mu.Unlock()
		}
		return nil
	}, 64, func(string, ...any) {})
	m.emitOnce.Do(func() { m.emitter = e })
	id, _, _, _, _, _, _, _, derr := m.CreateSession(root, 0, nsLeader(t),
		"login", "", "", "", "", 0, "pts/1", "", false, "", "", nil)
	if derr != nil {
		t.Fatal(derr)
	}
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) || rec.Type != "tty" || rec.Class != "user" {
		t.Errorf("type %q, class %q, want tty, user", rec.Type, rec.Class)
	}
	now := func() string {
		mu.Lock()
		defer mu.Unlock()
		return strings.Join(said, " ")
	}
	if !settle(func() bool { return strings.Count(now(), "New") == 2 }) || now() != "UserNew SessionNew" {
		t.Errorf("announced %q, want UserNew SessionNew", now())
	}
}
