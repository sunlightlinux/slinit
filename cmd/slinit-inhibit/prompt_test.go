package main

import (
	"os"
	"testing"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// The login manager learns that polkit may ask for a password from the
// message header, and only without --no-ask-password.
func TestInhibitAllowsThePrompt(t *testing.T) {
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { null.Close() }) // after the connections are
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
	saw := make(chan bool, 1)
	if err := daemon.ExportMethodTable(map[string]any{
		"Inhibit": func(msg dbus.Message, what, who, why, mode string) (dbus.UnixFD, *dbus.Error) {
			saw <- msg.Flags&dbus.FlagAllowInteractiveAuthorization != 0
			return dbus.UnixFD(null.Fd()), nil
		},
	}, login1Path, managerIface); err != nil {
		t.Fatal(err)
	}
	conn := dial()
	for _, may := range []bool{true, false} {
		b := systemBus{conn: conn, obj: conn.Object(login1Dest, login1Path), interactive: may}
		fd, err := b.Inhibit("sleep", "me", "test", "block")
		if err != nil {
			t.Fatalf("interactive %v: %v", may, err)
		}
		_ = unix.Close(fd)
		if got := <-saw; got != may {
			t.Errorf("interactive %v: the daemon saw %v", may, got)
		}
	}
}
