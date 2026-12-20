package main

import (
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// The login manager learns that polkit may ask for a password from the
// message header, and only without --no-ask-password.
func TestCallsAllowThePrompt(t *testing.T) {
	addr := dbustest.PrivateBus(t)
	dial := func() *dbus.Conn {
		c, err := dbus.Connect(addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	daemon := dial()
	if _, err := daemon.RequestName(login1Dest, dbus.NameFlagDoNotQueue); err != nil {
		t.Fatal(err)
	}
	if err := daemon.ExportMethodTable(map[string]any{
		"LockSession": func(msg dbus.Message, id string) (bool, string, *dbus.Error) {
			return msg.Flags&dbus.FlagAllowInteractiveAuthorization != 0, id, nil
		},
		"LockSessions": func(msg dbus.Message) (bool, *dbus.Error) {
			return msg.Flags&dbus.FlagAllowInteractiveAuthorization != 0, nil
		},
	}, login1Path, managerIface); err != nil {
		t.Fatal(err)
	}
	conn := dial()
	for _, may := range []bool{true, false} {
		b := &systemBus{conn: conn, interactive: may}
		body, err := b.Call(login1Path, managerIface, "LockSession", "c2")
		if err != nil || len(body) != 2 || body[0] != may || body[1] != "c2" {
			t.Errorf("interactive %v: LockSession saw %v, %v", may, body, err)
		}
		body, err = b.Call(login1Path, managerIface, "LockSessions")
		if err != nil || len(body) != 1 || body[0] != may {
			t.Errorf("interactive %v: LockSessions saw %v, %v", may, body, err)
		}
	}
}
