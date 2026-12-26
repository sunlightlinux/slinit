package main

import (
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

func TestLogControlLevels(t *testing.T) {
	m := usersBus(t)
	l := &logControl{m}
	level := func() any {
		t.Helper()
		v, err := l.Get(logControlIface, "LogLevel")
		if err != nil {
			t.Fatal(err)
		}
		return v.Value()
	}
	debugLogged := func() bool {
		return strings.Contains(stderrOf(t, func() { m.dbgf("a line for debugging") }), "a line for debugging")
	}
	if level() != "info" || debugLogged() {
		t.Errorf("starts at %v, debug lines logged: %v", level(), debugLogged())
	}
	set := func(sender dbus.Sender, name string, v any) string {
		var errName string
		_ = stderrOf(t, func() {
			if err := l.Set(sender, logControlIface, name, dbus.MakeVariant(v)); err != nil {
				errName = strings.TrimPrefix(err.Name, "org.freedesktop.DBus.Error.")
			}
		})
		return errName
	}
	for _, c := range []struct {
		sender dbus.Sender
		name   string
		value  any
		err    string
		level  string // after it
	}{
		{alice, "LogLevel", "debug", "AccessDenied", "info"},
		{":1.gone", "LogLevel", "debug", "AccessDenied", "info"},
		{root, "LogLevel", "debug", "", "debug"},
		{alice, "LogLevel", "info", "AccessDenied", "debug"},
		{root, "LogLevel", "warning", "NotSupported", "debug"},
		{root, "LogLevel", "loud", "InvalidArgs", "debug"},
		{root, "LogLevel", uint32(6), "InvalidArgs", "debug"},
		{root, "LogTarget", "console", "", "debug"},
		{root, "LogTarget", "kmsg", "NotSupported", "debug"},
		{root, "SyslogIdentifier", "x", "PropertyReadOnly", "debug"},
		{root, "Nothing", "x", "UnknownProperty", "debug"},
		{root, "LogLevel", "info", "", "info"},
	} {
		if err := set(c.sender, c.name, c.value); err != c.err {
			t.Errorf("%s sets %s to %v: error %q, want %q", c.sender, c.name, c.value, err, c.err)
		}
		if got := level(); got != c.level {
			t.Errorf("%s set %s to %v: level %v, want %s", c.sender, c.name, c.value, got, c.level)
		}
		if on := debugLogged(); on != (c.level == "debug") {
			t.Errorf("at level %s, debug lines logged: %v", c.level, on)
		}
	}
	if err := l.Set(root, iface, "LogLevel", dbus.MakeVariant("debug")); err == nil {
		t.Error("the level was set through another interface")
	}
	if said := stderrOf(t, func() { m.setLogLevel(logLevelDebug, "a test") }); !strings.Contains(said, "log level set to debug by a test") {
		t.Errorf("the change was not logged: %q", said)
	}
}

func TestLogControlObject(t *testing.T) {
	calls := answeredCalls()
	server, client := dbustest.Pair(t, calls.CloseReceivedFDs()...)
	m := &manager{conn: server, inhibitors: newInhibitRegistry()}
	m.registerLogControl()
	obj := client.Object(busName, logControlPath)
	var all map[string]dbus.Variant
	if err := obj.Call("org.freedesktop.DBus.Properties.GetAll", 0, logControlIface).Store(&all); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"LogLevel": "info", "LogTarget": "console", "SyslogIdentifier": "slinit-logind"} {
		if got := all[name].Value(); got != want {
			t.Errorf("%s = %v, want %s", name, got, want)
		}
	}
	var xml string
	if err := obj.Call("org.freedesktop.DBus.Introspectable.Introspect", 0).Store(&xml); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{logControlIface, `name="LogLevel" type="s" access="readwrite"`, `name="SyslogIdentifier" type="s" access="read"`} {
		if !strings.Contains(xml, want) {
			t.Errorf("the introspection does not have %s:\n%s", want, xml)
		}
	}
}

func TestVarlinkLogLevel(t *testing.T) {
	m, path := vlRootManager(t)
	v := vlDial(t, path)
	level := func() any {
		t.Helper()
		p, e := v.call("io.systemd.service.GetLogLevel", nil)
		if e != "" {
			t.Fatalf("GetLogLevel: %s", e)
		}
		return p["level"]
	}
	if got := level(); got != 6.0 {
		t.Errorf("level %v, want 6", got)
	}
	for _, c := range []struct {
		params map[string]any
		err    string
		level  float64
	}{
		{map[string]any{"level": 7}, "", 7},
		{map[string]any{"level": 3}, vlErrNotSupported, 7},
		{map[string]any{"level": 8}, vlErrInvalidParameter, 7},
		{map[string]any{"level": "info"}, vlErrInvalidParameter, 7},
		{nil, vlErrInvalidParameter, 7},
		{map[string]any{"level": 6, "x": 1}, vlErrInvalidParameter, 7},
		{map[string]any{"level": 6}, "", 6},
	} {
		if _, e := v.call("io.systemd.service.SetLogLevel", c.params); e != c.err {
			t.Errorf("SetLogLevel %v: %q, want %q", c.params, e, c.err)
		}
		if got := level(); got != c.level {
			t.Errorf("after SetLogLevel %v: level %v, want %v", c.params, got, c.level)
		}
	}
	orig := varlinkPeerPrivileged
	varlinkPeerPrivileged = func(*varlinkPeer) bool { return false }
	t.Cleanup(func() { varlinkPeerPrivileged = orig })
	if _, e := v.call("io.systemd.service.SetLogLevel", map[string]any{"level": 7}); e != vlErrPermissionDenied {
		t.Errorf("SetLogLevel from a user: %q, want PermissionDenied", e)
	}
	if got := level(); got != 6.0 || m.debug.Load() {
		t.Errorf("a user's SetLogLevel left the level at %v", got)
	}
}
