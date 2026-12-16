package main

import (
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// A login manager that has hung, the name still its own, must not hang
// the command with it. What may take its time is waited for.
func TestQuestionsToAHungDaemonEnd(t *testing.T) {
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
	release := make(chan struct{})
	hang := map[string]any{
		"GetSession":   func(string) (dbus.ObjectPath, *dbus.Error) { <-release; return "/", nil },
		"ListSessions": func() ([]string, *dbus.Error) { <-release; return nil, nil },
		"Suspend":      func(bool) *dbus.Error { <-release; return nil },
	}
	if err := daemon.ExportMethodTable(hang, login1Path, managerIface); err != nil {
		t.Fatal(err)
	}
	if err := daemon.ExportMethodTable(map[string]any{
		"GetAll": func(string) (map[string]dbus.Variant, *dbus.Error) { <-release; return nil, nil },
	}, login1Path, "org.freedesktop.DBus.Properties"); err != nil {
		t.Fatal(err)
	}
	prev := queryTimeout
	queryTimeout = 20 * time.Millisecond
	t.Cleanup(func() { queryTimeout = prev })
	b := &systemBus{conn: dial()}

	slept := make(chan error, 1)
	go func() { _, err := b.Call(login1Path, managerIface, "Suspend", false); slept <- err }()
	asked := make(chan error, 3)
	go func() { _, err := b.Call(login1Path, managerIface, "GetSession", "auto"); asked <- err }()
	go func() { _, err := b.GetAll(login1Path, managerIface); asked <- err }()
	go func() { asked <- dispatch(io.Discard, b, options{cmd: "list-sessions"}) }()
	for range 3 {
		select {
		case err := <-asked:
			if err == nil || !strings.Contains(err.Error(), "did not answer") {
				t.Errorf("error %v, want that the login manager did not answer", err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("a question to a hung login manager does not end")
		}
	}
	select {
	case err := <-slept:
		t.Errorf("the sleep was given up: %v", err)
	default:
	}
	close(release)
	if err := <-slept; err != nil {
		t.Errorf("Suspend: %v", err)
	}
}

// Nor does a bus daemon that takes the connection and says nothing.
func TestConnectToAHungBusEnds(t *testing.T) {
	dir, err := os.MkdirTemp("", "lc") // short enough for a socket's path
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := net.Listen("unix", dir+"/bus")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path="+dir+"/bus")
	prev := queryTimeout
	queryTimeout = 20 * time.Millisecond
	t.Cleanup(func() { queryTimeout = prev })
	done := make(chan error, 1)
	go func() { _, err := connect(); done <- err }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "did not answer") {
			t.Errorf("error %v, want that the bus daemon did not answer", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("connecting to a hung bus daemon does not end")
	}
}
