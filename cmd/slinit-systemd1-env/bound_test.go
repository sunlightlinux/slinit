package main

import (
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// stuckBus is a bus daemon that never says who a caller is.
type stuckBus struct{ release chan struct{} }

func (b *stuckBus) GetConnectionUnixUser(string) (uint32, *dbus.Error) {
	<-b.release
	return 1000, nil
}

// A caller the bus daemon never identifies is refused in bounded time.
func TestAuthorizeIsBounded(t *testing.T) {
	server, client := dbustest.Pair(t)
	bus := &stuckBus{release: make(chan struct{})}
	t.Cleanup(func() { close(bus.release) })
	if err := server.Export(bus, "/org/freedesktop/DBus", "org.freedesktop.DBus"); err != nil {
		t.Fatal(err)
	}
	old := busTimeout
	busTimeout = 50 * time.Millisecond
	t.Cleanup(func() { busTimeout = old })
	m := &manager{bus: client, uid: 1000}
	done := make(chan *dbus.Error, 1)
	go func() { done <- m.authorize(":1.10") }()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a caller nobody identified was let in")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("authorize still waiting on the bus daemon after 10 s")
	}
}
