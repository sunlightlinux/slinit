package dbusservice

import (
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// lateBus is a bus daemon to which another client's call comes in just
// before the service gives its name up.
type lateBus struct {
	conn *dbus.Conn
	call chan *dbus.Call
}

func (b *lateBus) RequestName(string, uint32) (uint32, *dbus.Error) { return 1, nil }

func (b *lateBus) ReleaseName(string) (uint32, *dbus.Error) {
	b.call <- b.conn.Object("org.test", "/org/test").Go("org.test.Work", 0, make(chan *dbus.Call, 1))
	return 1, nil
}

type worker struct{ entered, release chan struct{} }

func (w *worker) Work() (string, *dbus.Error) {
	close(w.entered)
	<-w.release
	return "done", nil
}

// A service that leaves because it was idle gives up its name first and
// answers the calls that were on their way. It used to leave with the name
// and the calls: the bus daemon does not send a call again, so the caller
// got NoReply.
func TestIdleExitAnswersTheLastCall(t *testing.T) {
	calls := TrackCalls()
	server, client := dbustest.Pair(t, calls.CloseReceivedFDs()...)
	bus := &lateBus{conn: client, call: make(chan *dbus.Call, 1)}
	if err := client.Export(bus, "/org/freedesktop/DBus", "org.freedesktop.DBus"); err != nil {
		t.Fatal(err)
	}
	s := &Service{Name: "t", Conn: server, Path: "/org/test", Iface: "org.test", Calls: calls,
		Get: func(string) (dbus.Variant, bool) { return dbus.Variant{}, false }}
	w := &worker{entered: make(chan struct{}), release: make(chan struct{})}
	if err := s.Export(w); err != nil {
		t.Fatal(err)
	}
	if err := s.Claim("org.test"); err != nil {
		t.Fatal(err)
	}
	left := make(chan error, 1)
	go func() { left <- s.WaitIdle(4 * time.Millisecond) }()

	var call *dbus.Call
	select {
	case call = <-bus.call:
	case err := <-left:
		t.Fatalf("left (%v) without giving up the bus name", err)
	case <-time.After(10 * time.Second):
		t.Fatal("not idle after 10 s")
	}
	<-w.entered
	select {
	case <-left:
		t.Error("left with a call unanswered")
	default:
	}
	close(w.release)
	if err := <-left; err != nil {
		t.Errorf("WaitIdle: %v", err)
	}
	server.Close()
	select {
	case <-call.Done:
		if call.Err != nil {
			t.Errorf("the last call: %v", call.Err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the last call was never answered")
	}
}
