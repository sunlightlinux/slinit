package journal

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Told to hurry, a sender of lines neither waits for its turn nor, beyond
// the time for all its lines, for the listener. What does not get through is
// counted and stays in the ring.
func TestEmitHurry(t *testing.T) {
	if err := InitIDs("h"); err != nil {
		t.Skip(err)
	}
	path := filepath.Join(t.TempDir(), "ev.sock")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close() // it reads nothing
	ring := NewEventBuffer(8192)
	e := NewEmitter(ring, path)
	defer e.Close()
	e.lines <- struct{}{} // the turn of another, for ever
	var h Hurry
	waiting := make(chan error, 1)
	go func() { waiting <- e.EmitHurry(benchLogLineEvent([]byte("waits")), &h) }()
	select {
	case <-waiting:
		t.Fatal("a line went out of turn")
	case <-time.After(50 * time.Millisecond):
	}
	start := time.Now()
	h.Begin(100 * time.Millisecond)
	if err := <-waiting; err != nil {
		t.Errorf("the line that waited, with room in the queue: %v", err)
	}
	const n = 5000 // more than the queue takes
	for range n {
		_ = e.EmitHurry(benchLogLineEvent([]byte("a line")), &h)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("%d lines took %v", n, d)
	}
	if sent, dropped := e.Stats(); sent == 0 || dropped == 0 || sent+dropped != n+1 || e.missed.Load() != dropped {
		t.Errorf("sent %d, dropped %d, missed %d of %d", sent, dropped, e.missed.Load(), n+1)
	}
	if ring.Len() != n+1 {
		t.Errorf("the ring has %d of %d", ring.Len(), n+1)
	}
}

// A sender that hurries does not dial, neither again for a line that found the
// listener gone nor for the lines after it. The next that does not hurry does.
func TestEmitHurryDoesNotDial(t *testing.T) {
	if err := InitIDs("h"); err != nil {
		t.Skip(err)
	}
	path := filepath.Join(t.TempDir(), "ev.sock")
	listen := func() *net.UnixConn {
		l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := listen()
	e := NewEmitter(nil, path)
	defer e.Close()
	if err := e.Emit(benchStateEvent()); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	defer listen().Close()
	var h Hurry
	h.Begin(time.Minute)
	for i := range 3 {
		if err := e.EmitHurry(benchLogLineEvent([]byte("a line")), &h); err == nil {
			t.Errorf("line %d: dialed", i+1)
		}
	}
	if err := e.Emit(benchStateEvent()); err != nil {
		t.Errorf("the next event, to the new listener: %v", err)
	}
}
