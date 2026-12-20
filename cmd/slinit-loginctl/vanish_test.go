package main

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// SetUserLinger asks polkit as its own argument says, not as the message
// header does: without --no-ask-password it has to say yes, or lingering
// for somebody else is refused with nobody asked for a password.
func TestLingerLetsPolkitAsk(t *testing.T) {
	for _, c := range []struct {
		argv []string
		want string
	}{
		{[]string{"enable-linger", "1000"}, "SetUserLinger 1000 true true"},
		{[]string{"disable-linger", "1000"}, "SetUserLinger 1000 false true"},
		{[]string{"--no-ask-password", "enable-linger", "1000"}, "SetUserLinger 1000 true false"},
	} {
		b := newFakeBus()
		run(t, b, c.argv...)
		if !slices.Equal(b.calls, []string{c.want}) {
			t.Errorf("%v: calls %q, want %q", c.argv, b.calls, c.want)
		}
	}
}

// A session or user that ended between the list and the question about it
// is left out, as loginctl leaves it out: it was listed, its row empty.
func TestListsLeaveOutWhatHasEnded(t *testing.T) {
	b := &endedBus{newFakeBus(), "org.freedesktop.DBus.Error.UnknownInterface"}
	delete(b.props, dbus.ObjectPath("/org/freedesktop/login1/session/c10"))
	delete(b.props, dbus.ObjectPath("/org/freedesktop/login1/user/_1000"))
	if out := runQuiet(t, b, "list-sessions"); strings.Contains(out, "c10") || !strings.Contains(out, "c2") || !strings.Contains(out, "\n1 sessions listed.") {
		t.Errorf("list-sessions:\n%s", out)
	}
	if out := runQuiet(t, b, "list-users"); strings.Contains(out, "sluser") || !strings.Contains(out, "\n0 users listed.") {
		t.Errorf("list-users:\n%s", out)
	}
	for cmd, want := range map[string]int{"list-sessions": 1, "list-users": 0} {
		out := runQuiet(t, b, cmd, "--json=short")
		var rows []map[string]any
		if err := json.Unmarshal([]byte(out), &rows); err != nil || rows == nil || len(rows) != want {
			t.Errorf("%s --json: %d rows in %q (%v), want %d", cmd, len(rows), out, err, want)
		}
	}
}

// endedBus answers GetAll on an object that is gone with the error name, as
// the daemon does: UnknownInterface from slinit-logind (godbus, with nothing
// exported there any more), UnknownObject from systemd-logind.
type endedBus struct {
	*fakeBus
	name string
}

func (b *endedBus) GetAll(p dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	if m, ok := b.props[p]; ok {
		return m, nil
	}
	return nil, dbus.Error{Name: b.name, Body: []any{"gone"}}
}

// runQuiet is run for any login1, with nothing on stderr.
func runQuiet(t *testing.T, b login1, args ...string) string {
	t.Helper()
	out, errs := runBoth(t, b, args...)
	if errs != "" {
		t.Errorf("%v: stderr %q", args, errs)
	}
	return out
}

func runBoth(t *testing.T, b login1, args ...string) (string, string) {
	t.Helper()
	o, err := parseArgs(args)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	orig := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = orig }()
	var out bytes.Buffer
	if err := dispatch(&out, b, o); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	errs, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return out.String(), string(errs)
}

// Only an object that is gone is passed over in silence, whichever login
// manager says so; any other failure is told.
func TestListsTellWhyOneIsLeftOut(t *testing.T) {
	const pre = "org.freedesktop.DBus.Error."
	for name, quiet := range map[string]bool{
		pre + "UnknownInterface": true, pre + "UnknownObject": true, pre + "NoSuchObject": true,
		pre + "AccessDenied": false, pre + "NoReply": false,
	} {
		b := &endedBus{newFakeBus(), name}
		delete(b.props, dbus.ObjectPath("/org/freedesktop/login1/session/c10"))
		out, errs := runBoth(t, b, "list-sessions")
		if strings.Contains(out, "c10") {
			t.Errorf("%s: c10 listed:\n%s", name, out)
		}
		if quiet != (errs == "") || !quiet && (!strings.Contains(errs, "session c10") || !strings.Contains(errs, "gone")) {
			t.Errorf("%s: stderr %q", name, errs)
		}
	}
}
