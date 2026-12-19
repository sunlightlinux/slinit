package config

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A unit without Type= is a dbus one when it has a BusName=, and a oneshot
// when it has no ExecStart= (service_add_extras). Both used to be plain
// process services: the one was started at the fork, before its name was
// on the bus, and what is ordered after it started too early; the other
// could not start, for want of a command.
func TestSystemdTypeWithoutType(t *testing.T) {
	for _, tc := range []struct {
		name, unit, bus string
		typ             service.ServiceType
	}{
		{name: "bus name", unit: "BusName=org.example.A\nExecStart=/bin/d", bus: "org.example.A", typ: service.TypeProcess},
		{name: "bus name, simple", unit: "Type=simple\nBusName=org.example.A\nExecStart=/bin/d", typ: service.TypeProcess},
		{name: "unknown type", unit: "Type=nosuch\nBusName=org.example.A\nExecStart=/bin/d", bus: "org.example.A", typ: service.TypeProcess},
		{name: "stop only", unit: "RemainAfterExit=yes\nExecStop=/bin/x", typ: service.TypeScripted},
		{name: "command", unit: "ExecStart=/bin/d\nExecStop=/bin/x", typ: service.TypeProcess},
		{name: "nothing to run", unit: "Nice=1", typ: service.TypeProcess},
	} {
		d, warns := loadSystemdDirect(t, "[Service]\n"+tc.unit+"\n")
		if d.Type != tc.typ || d.BusName != tc.bus {
			t.Errorf("%s: type %v, bus-name %q; want %v, %q (%s)", tc.name, d.Type, d.BusName, tc.typ, tc.bus, strings.Join(warns, "; "))
		}
	}
}

// A byte order mark hid the first section header, and with it the whole
// [Unit] section, without a word.
func TestSystemdByteOrderMark(t *testing.T) {
	d, _ := loadSystemdDirect(t, "\ufeff[Unit]\nDescription=marked\n[Service]\nExecStart=/bin/d\n")
	if d.Description != "marked" {
		t.Errorf("description = %q, want marked", d.Description)
	}
}
