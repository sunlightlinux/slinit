package main

import (
	"net"
	"path/filepath"
	"testing"
	"time"
)

// A bus daemon that takes the connection and says nothing leaves the NTP
// state unknown in bounded time; status hung on it.
func TestNTPOverBusIsBounded(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "bus")
	ln, err := net.Listen("unix", sock) // connections wait in its backlog
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	t.Setenv("DBUS_SYSTEM_BUS_ADDRESS", "unix:path="+sock)
	old := ntpBusTimeout
	ntpBusTimeout = 50 * time.Millisecond
	t.Cleanup(func() { ntpBusTimeout = old })
	done := make(chan bool, 1)
	go func() {
		_, known := ntpOverBus()
		done <- known
	}()
	select {
	case known := <-done:
		if known {
			t.Error("the state is known without an answer")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting on the bus daemon after 10 s")
	}
}
