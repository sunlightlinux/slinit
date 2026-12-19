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
		{"SetHostname", func() *dbus.Error { return w.s.SetHostname(who, "node1", false) }},
		{"SetStaticHostname", func() *dbus.Error { return w.s.SetStaticHostname(who, "node2", false) }},
		{"SetPrettyHostname", func() *dbus.Error { return w.s.SetPrettyHostname(who, "Node 2", false) }},
		{"SetIconName", func() *dbus.Error { return w.s.SetIconName(who, "computer-x", false) }},
		{"SetChassis", func() *dbus.Error { return w.s.SetChassis(who, "vm", false) }},
		{"SetDeployment", func() *dbus.Error { return w.s.SetDeployment(who, "prod", false) }},
		{"SetLocation", func() *dbus.Error { return w.s.SetLocation(who, "Rack 5", false) }},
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
