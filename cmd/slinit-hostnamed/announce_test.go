package main

import (
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
	"github.com/sunlightlinux/slinit/pkg/hostname"
)

// Every change is answered when there is a bus to announce it on.
// SetStaticHostname read HostnameSource for its announcement under the
// lock that property takes, and hung, as did every change after it.
func TestChangesAreAnnouncedAndAnswered(t *testing.T) {
	w := newWorld(t)
	w.s.svc.Conn, _ = dbustest.Pair(t)
	const who = ":1.9"
	for _, c := range []struct {
		name string
		call func() *dbus.Error
	}{
		{"SetHostname", func() *dbus.Error { return w.s.SetHostname(who, dbus.Message{}, "node1", false) }},
		{"SetStaticHostname", func() *dbus.Error { return w.s.SetStaticHostname(who, dbus.Message{}, "node2", false) }},
		{"SetPrettyHostname", func() *dbus.Error { return w.s.SetPrettyHostname(who, dbus.Message{}, "Node 2", false) }},
		{"SetIconName", func() *dbus.Error { return w.s.SetIconName(who, dbus.Message{}, "computer-x", false) }},
		{"SetChassis", func() *dbus.Error { return w.s.SetChassis(who, dbus.Message{}, "vm", false) }},
		{"SetDeployment", func() *dbus.Error { return w.s.SetDeployment(who, dbus.Message{}, "prod", false) }},
		{"SetLocation", func() *dbus.Error { return w.s.SetLocation(who, dbus.Message{}, "Rack 5", false) }},
		{"SetTags", func() *dbus.Error { return w.s.SetTags(who, dbus.Message{}, []string{"a"}) }},
		{"AddAndRemoveTags", func() *dbus.Error { return w.s.AddAndRemoveTags(who, dbus.Message{}, []string{"b"}, nil) }},
	} {
		done := make(chan *dbus.Error, 1)
		go func() { done <- c.call() }()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s does not return", c.name)
		}
	}
}

// The file is written and the kernel refuses the name, as in a container:
// the call fails, and whoever shows StaticHostname is told all the same.
func TestStaticHostnameIsAnnouncedWhenTheKernelRefuses(t *testing.T) {
	w := newWorld(t)
	conn, client := dbustest.Pair(t)
	w.s.svc.Conn = conn
	sigs := make(chan *dbus.Signal, 4)
	client.Signal(sigs)
	hostname.SetKernelHostname = func(string) (bool, error) { return false, syscall.EPERM }
	if got := errName(w.s.SetStaticHostname(":1.9", dbus.Message{}, "desk", false)); got != "org.freedesktop.DBus.Error.Failed" {
		t.Errorf("error %q, want Failed", got)
	}
	if got := hostname.ReadStatic(); got != "desk" {
		t.Fatalf("/etc/hostname has %q", got)
	}
	// A second change that is announced, so that there is an end to wait for.
	if err := w.s.SetLocation(":1.9", dbus.Message{}, "Attic", false); err != nil {
		t.Fatal(err)
	}
	select {
	case s := <-sigs:
		if ch := s.Body[1].(map[string]dbus.Variant); ch["StaticHostname"].Value() != "desk" {
			t.Errorf("announced %v, want StaticHostname", ch)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("nothing announced")
	}
}
