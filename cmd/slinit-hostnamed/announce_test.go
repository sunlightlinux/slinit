package main

import (
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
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
