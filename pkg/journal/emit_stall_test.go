package journal

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func initIDsForStallTest(t *testing.T) {
	t.Helper()
	resetIDsForTest()
	if err := InitIDs("test-host"); err != nil {
		t.Skipf("InitIDs failed: %v", err)
	}
	t.Cleanup(resetIDsForTest)
}

// listenUnixgram binds a datagram socket at path that nothing reads
// unless the test does: slinit-journald stopped, or its queue full.
func listenUnixgram(t *testing.T, path string) *net.UnixConn {
	t.Helper()
	ln, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatalf("listen unixgram: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

// Every state transition emits an event with the scheduling lock held.
// Once slinit-journald stopped reading, each send waited out its 10 ms
// deadline, so every transition cost 10 ms of the lock for as long as
// journald stayed stalled. Once the listener has taken nothing for
// emitStallWindow, sends do not wait until one goes through again.
func TestEmitStalledListenerDoesNotSlowEmit(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	ln := listenUnixgram(t, p)
	e := NewEmitter(NewEventBuffer(MinBufferCap), p)
	defer e.Close()

	t0 := time.Now()
	for i := 0; i < 1000; i++ {
		e.Emit(&Event{Msg: fmt.Sprintf("event %d", i)})
	}
	took := time.Since(t0)
	sent, dropped := e.Stats()
	t.Logf("1000 emits to a stalled listener: %v (sent=%d dropped=%d)", took.Round(time.Millisecond), sent, dropped)
	if took > time.Second {
		t.Fatalf("1000 emits to a stalled listener took %v", took.Round(time.Millisecond))
	}

	// Once journald reads again, events reach it again.
	buf := make([]byte, 64*1024)
	for {
		ln.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		if _, err := ln.Read(buf); err != nil {
			break
		}
	}
	if err := e.Emit(&Event{Msg: "after the stall"}); err != nil {
		t.Fatalf("emit after the listener drained: %v", err)
	}
	ln.SetReadDeadline(time.Now().Add(time.Second))
	n, err := ln.Read(buf)
	if err != nil {
		t.Fatalf("the listener got nothing after it drained: %v", err)
	}
	if ev := string(buf[:n]); !strings.Contains(ev, "after the stall") {
		t.Errorf("the listener got %q", ev)
	}
}

// A listener that keeps reading but pauses now and then - slinit-journald
// fsyncing or rotating its file - is not a stalled one. After one send
// timed out during such a pause, every later send made one non-waiting
// attempt until one got through, so a burst lost most of its events, and
// journald replays the ring only when it starts. A send now waits as it
// always did until the listener has taken nothing for emitStallWindow.
func TestEmitBrieflyPausingListenerLosesNothingNew(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	ln := listenUnixgram(t, p)
	e := NewEmitter(NewEventBuffer(MinBufferCap), p)
	defer e.Close()
	var got atomic.Int64
	go func() {
		buf := make([]byte, 65536)
		for {
			if _, err := ln.Read(buf); err != nil {
				return
			}
			if got.Add(1)%1000 == 0 {
				time.Sleep(30 * time.Millisecond)
			}
		}
	}()
	const events = 5000
	t0 := time.Now()
	for i := 0; i < events; i++ {
		e.Emit(&Event{Msg: fmt.Sprintf("event %d", i)})
	}
	took := time.Since(t0)
	sent, dropped := e.Stats()
	for deadline := time.Now().Add(2 * time.Second); got.Load() < int64(sent) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	t.Logf("%d emits took %v; the listener got %d (sent=%d dropped=%d)",
		events, took.Round(time.Millisecond), got.Load(), sent, dropped)
	// Each pause can cost a few events, as it always could: a send still
	// gives up after 10 ms.
	if n := got.Load(); n < events-50 {
		t.Errorf("a listener pausing 30 ms every 1000 events got %d of %d", n, events)
	}
}

// The emitter keeps its connected socket, and nothing dropped it when the
// listener went away: after slinit-journald restarted, every send went to
// the old, closed socket and failed with ECONNREFUSED, and no live event
// reached the new daemon until PID 1 itself restarted.
func TestEmitReconnectsAfterListenerRestart(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	ln := listenUnixgram(t, p)
	e := NewEmitter(nil, p)
	defer e.Close()
	if err := e.Emit(&Event{Msg: "before the restart"}); err != nil {
		t.Fatalf("emit: %v", err)
	}
	buf := make([]byte, 64*1024)
	ln.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := ln.Read(buf); err != nil {
		t.Fatalf("the first listener got nothing: %v", err)
	}

	// journald restarts: the old socket goes, a new one binds the path.
	ln.Close()
	os.Remove(p)
	// An event while no daemon is there is lost, as it always was.
	e.Emit(&Event{Msg: "while it is down"})
	ln2 := listenUnixgram(t, p)

	var firstErr error
	for i := 0; i < 100; i++ {
		if err := e.Emit(&Event{Msg: fmt.Sprintf("after the restart %d", i)}); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	ln2.SetReadDeadline(time.Now().Add(time.Second))
	n, err := ln2.Read(buf)
	sent, dropped := e.Stats()
	if err != nil {
		t.Fatalf("the restarted listener got nothing (read: %v); sent=%d dropped=%d; first emit error: %v",
			err, sent, dropped, firstErr)
	}
	if ev := string(buf[:n]); !strings.Contains(ev, "after the restart 0") {
		t.Errorf("the restarted listener's first event is %q", ev)
	}
}

// With no listener bound, every Emit dialed the socket again (and
// marshalled the event first): about 5.7 us and 7 allocations per event,
// against some 245 ns for the ring push alone, on every state transition
// of a system not running slinit-journald. After a failed dial the
// emitter does not dial again for emitRedialBackoff, unless the socket
// file it found missing has since appeared.
func TestEmitBacksOffDialWithoutListener(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	e := NewEmitter(nil, p)
	defer e.Close()

	// No socket file: the second emit returns the first dial's error
	// rather than dialing again, which would make a new one.
	err1 := e.Emit(&Event{Msg: "nobody there"})
	if err1 == nil {
		t.Fatal("emit with no listener reported success")
	}
	if err2 := e.Emit(&Event{Msg: "still nobody"}); err2 != err1 {
		t.Errorf("emit inside the backoff dialed again: %v", err2)
	}

	// slinit-journald binding the path ends the wait at the next probe
	// (at most emitProbeInterval later; wound back here).
	ln := listenUnixgram(t, p)
	buf := make([]byte, 64*1024)
	e.connMu.Lock()
	e.probedAt = time.Time{}
	e.connMu.Unlock()
	if err := e.Emit(&Event{Msg: "journald is up"}); err != nil {
		t.Fatalf("emit after the socket appeared: %v", err)
	}
	ln.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := ln.Read(buf); err != nil {
		t.Fatalf("listener got nothing after it bound: %v", err)
	}

	// A stale socket file nobody answers on (ECONNREFUSED) is not
	// redialed until the backoff has passed.
	e.Close()
	ln.Close()
	if err := e.Emit(&Event{Msg: "refused"}); err == nil {
		t.Fatal("emit to a closed listener reported success")
	}
	os.Remove(p)
	ln = listenUnixgram(t, p)
	if err := e.Emit(&Event{Msg: "inside the backoff"}); err == nil {
		t.Error("emit inside the backoff dialed the socket")
	}
	ln.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, err := ln.Read(buf); err == nil {
		t.Fatalf("emit inside the backoff reached the listener: %q", buf[:n])
	}
	e.connMu.Lock()
	e.dialRetryAt = time.Time{}
	e.connMu.Unlock()
	if err := e.Emit(&Event{Msg: "after the backoff"}); err != nil {
		t.Fatalf("emit after the backoff: %v", err)
	}
	ln.SetReadDeadline(time.Now().Add(time.Second))
	n, err := ln.Read(buf)
	if err != nil {
		t.Fatalf("listener got nothing after the backoff: %v", err)
	}
	if !strings.Contains(string(buf[:n]), "after the backoff") {
		t.Errorf("listener got %q", buf[:n])
	}
}

// Inside the backoff after an ENOENT dial, every emit used to call
// access(2) on the socket path to see whether slinit-journald had bound
// it. The check now runs at most once per emitProbeInterval: a socket
// that appears is dialed at the first emit after the interval, not
// before it.
func TestEmitProbesForSocketAtMostOncePerInterval(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	e := NewEmitter(nil, p)
	defer e.Close()

	err1 := e.Emit(&Event{Msg: "nobody there"})
	if err1 == nil {
		t.Fatal("emit with no listener reported success")
	}
	e.connMu.Lock()
	probed := e.probedAt
	e.connMu.Unlock()
	if probed.IsZero() {
		t.Fatal("a failed dial did not count as a probe")
	}

	// The socket appears inside the interval: not looked for yet.
	ln := listenUnixgram(t, p)
	e.connMu.Lock()
	e.probedAt = time.Now()
	e.connMu.Unlock()
	if err := e.Emit(&Event{Msg: "inside the interval"}); err != err1 {
		t.Fatalf("emit inside the probe interval looked for the socket: %v", err)
	}

	// Once the interval has passed, the next emit finds and dials it.
	e.connMu.Lock()
	e.probedAt = time.Now().Add(-emitProbeInterval)
	e.connMu.Unlock()
	if err := e.Emit(&Event{Msg: "after the interval"}); err != nil {
		t.Fatalf("emit after the probe interval: %v", err)
	}
	buf := make([]byte, 64*1024)
	ln.SetReadDeadline(time.Now().Add(time.Second))
	n, err := ln.Read(buf)
	if err != nil {
		t.Fatalf("listener got nothing after the interval: %v", err)
	}
	if !strings.Contains(string(buf[:n]), "after the interval") {
		t.Errorf("listener got %q", buf[:n])
	}
}

// slinit-journald restarted while nothing was emitted: the first event finds
// the old socket closed and goes to the new one. It used to be dropped.
func TestEmitSendsAgainAfterRefused(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	ln := listenUnixgram(t, p)
	e := NewEmitter(nil, p)
	defer e.Close()
	if err := e.Emit(&Event{Msg: "before"}); err != nil {
		t.Fatal(err)
	}
	ln.Close()
	os.Remove(p)
	ln = listenUnixgram(t, p)
	if err := e.Emit(&Event{Msg: "first after"}); err != nil {
		t.Errorf("emit: %v", err)
	}
	wantNext(t, ln, "first after")
}

// Once a listener is expected, the next emit dials, whichever way the last
// dial failed.
func TestExpectListenerEndsBackoff(t *testing.T) {
	initIDsForStallTest(t)
	for _, stale := range []bool{false, true} {
		p := filepath.Join(t.TempDir(), "events.sock")
		if stale { // a socket file nobody answers on
			ln := listenUnixgram(t, p)
			ln.Close() // leaves the file
		}
		e := NewEmitter(nil, p)
		defer e.Close()
		if err := e.Emit(&Event{Msg: "nobody"}); err == nil {
			t.Fatal("emit with no listener reported success")
		}
		os.Remove(p)
		ln := listenUnixgram(t, p)
		e.ExpectListener()
		if err := e.Emit(&Event{Msg: "expected"}); err != nil {
			t.Errorf("stale file %v: %v", stale, err)
		}
		wantNext(t, ln, "expected")
	}
}

func wantNext(t *testing.T, ln *net.UnixConn, msg string) {
	t.Helper()
	buf := make([]byte, 64*1024)
	ln.SetReadDeadline(time.Now().Add(time.Second))
	n, err := ln.Read(buf)
	if err != nil || !strings.Contains(string(buf[:n]), msg) {
		t.Errorf("listener got %q, %v; want %q", buf[:n], err, msg)
	}
}

// Two emits hold the old connection when the daemon has restarted: the one
// refused first closes it, and the other must be sent again all the same.
func TestEmitSendsAgainAfterConnClosedByAnother(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	ln := listenUnixgram(t, p)
	e := NewEmitter(nil, p)
	defer e.Close()
	for _, stalled := range []bool{false, true} { // both ways of sending
		if err := e.Emit(&Event{Msg: "before"}); err != nil {
			t.Fatal(err)
		}
		wantNext(t, ln, "before")
		e.conn.Close()
		if stalled {
			e.stalledSince.Store(1)
		}
		if err := e.Emit(&Event{Msg: "again"}); err != nil {
			t.Errorf("stalled %v: %v", stalled, err)
			return
		}
		wantNext(t, ln, "again")
	}
}

// Many emitters over many restarts, with none of the events in between.
func TestEmitConcurrentAcrossRestarts(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	e := NewEmitter(nil, p)
	defer e.Close()
	ln := listenUnixgram(t, p)
	const emitters = 4
	for round := range 200 {
		var wg sync.WaitGroup
		for range emitters {
			wg.Go(func() {
				if err := e.Emit(&Event{Msg: "m"}); err != nil {
					t.Errorf("round %d: %v", round, err)
				}
			})
		}
		wg.Wait()
		for range emitters {
			wantNext(t, ln, "m")
		}
		if t.Failed() {
			return
		}
		ln.Close()
		os.Remove(p)
		ln = listenUnixgram(t, p)
	}
}

// Events the listener had no room for are counted in the journal itself.
func TestEmitNotesMissedEvents(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	ln := listenUnixgram(t, p)
	ring := NewEventBuffer(4096)
	e := NewEmitter(ring, p)
	defer e.Close()
	var missed int
	for missed < 3 {
		if e.Emit(&Event{Msg: "fill"}) != nil {
			missed++
		}
	}
	buf := make([]byte, 64*1024)
	for {
		ln.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		if _, err := ln.Read(buf); err != nil {
			break
		}
	}
	for range 3 { // one note, not one after each
		if err := e.Emit(&Event{Msg: "room"}); err != nil {
			t.Fatal(err)
		}
	}
	wantNext(t, ln, "room")
	wantNext(t, ln, "3 events did not get through")
	wantNext(t, ln, "room")
	wantNext(t, ln, "room")
	e.missed.Store(2) // again within the second: told later
	for range 2 {
		e.Emit(&Event{Msg: "soon"})
		wantNext(t, ln, "soon")
	}
	notes := 0
	evs, _ := ring.Snapshot()
	for _, ev := range evs {
		if strings.Contains(ev.Msg, "did not get through") {
			notes++
		}
	}
	if notes != 1 {
		t.Errorf("%d notes in the ring, want 1", notes)
	}

	// The clock set back does not silence it, and the next daemon is told
	// too.
	e.missed.Store(5)
	e.notedAt.Store(time.Now().Add(24 * time.Hour).UnixNano())
	ln.Close()
	os.Remove(p)
	ln = listenUnixgram(t, p)
	e.Emit(&Event{Msg: "new daemon"})
	wantNext(t, ln, "new daemon")
	wantNext(t, ln, "5 events did not get through")
}

// The longest message the ring takes goes over the socket too.
func TestEmitLongestMessage(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	ln := listenUnixgram(t, p)
	e := NewEmitter(nil, p)
	defer e.Close()
	if err := e.Emit(&Event{Msg: strings.Repeat("x", MaxMessageLen)}); errors.Is(err, unix.ENOBUFS) {
		if e.missed.Load() != 1 {
			t.Error("an event the kernel had no memory for is not counted")
		}
		t.Skip("the kernel has no piece of memory this large now")
	} else if err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, MaxEventSize)
	ln.SetReadDeadline(time.Now().Add(time.Second))
	if n, err := ln.Read(buf); err != nil || n < MaxMessageLen {
		t.Errorf("read %d bytes, %v", n, err)
	}
}

// An emit that began just before the one that wrote a note is not the clock
// set back: no second note.
func TestEmitNotesOnceForOverlappingEmits(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	ln := listenUnixgram(t, p)
	e := NewEmitter(nil, p)
	defer e.Close()
	if err := e.Emit(&Event{Msg: "first"}); err != nil {
		t.Fatal(err)
	}
	wantNext(t, ln, "first")
	now := time.Now()
	e.missed.Store(1)
	e.noteMissed(now)
	wantNext(t, ln, "1 events did not get through")
	e.missed.Store(1)
	e.noteMissed(now.Add(-time.Millisecond))
	if n := e.missed.Load(); n != 1 {
		t.Errorf("%d missed left, want 1: a second note was written", n)
	}
}

// A message that grows past MaxEventSize when encoded is cut to fit, and no
// further than that; one that fits is whole.
func TestFitEvent(t *testing.T) {
	initIDsForStallTest(t)
	for _, c := range []struct {
		name, msg string
		whole     bool
	}{
		{"plain", strings.Repeat("x", MaxMessageLen), true},
		{"few quotes", strings.Repeat("\"", 200*1024), true},
		{"quotes", strings.Repeat("\"", MaxMessageLen), false},
		{"control", strings.Repeat("\x01", MaxMessageLen), false},
		{"mixed", strings.Repeat("x", MaxMessageLen/2) + strings.Repeat("\x01", MaxMessageLen/2), false},
		{"control first", strings.Repeat("\x01", 81*1024) + strings.Repeat("x", MaxMessageLen-81*1024), false},
		{"not UTF-8", strings.Repeat("\xff", MaxMessageLen), false},
	} {
		ring := NewEventBuffer(32)
		e := NewEmitter(ring, filepath.Join(t.TempDir(), "none"))
		e.Emit(&Event{Msg: c.msg})
		evs, _ := ring.Snapshot()
		data, err := evs[0].MarshalJSONL()
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := evs[0].Msg; !strings.HasPrefix(c.msg, got) || (got == c.msg) != c.whole {
			t.Errorf("%s: %d of %d bytes kept, want whole %v", c.name, len(got), len(c.msg), c.whole)
		}
		if !c.whole && len(data) < MaxEventSize-17*1024 {
			t.Errorf("%s: cut to %d encoded bytes, more than needed", c.name, len(data))
		}
	}
}

// An event the socket cannot carry is counted, like one it had no room for.
func TestEmitCountsTooLargeForSocket(t *testing.T) {
	initIDsForStallTest(t)
	p := filepath.Join(t.TempDir(), "events.sock")
	ln := listenUnixgram(t, p)
	e := NewEmitter(nil, p)
	defer e.Close()
	if err := e.Emit(&Event{Msg: "first"}); err != nil {
		t.Fatal(err)
	}
	wantNext(t, ln, "first")
	e.conn.SetWriteBuffer(4096)
	if err := e.Emit(&Event{Msg: strings.Repeat("x", 100*1024)}); !errors.Is(err, unix.EMSGSIZE) {
		t.Fatalf("emit: %v, want EMSGSIZE", err)
	}
	if err := e.Emit(&Event{Msg: "after"}); err != nil {
		t.Fatal(err)
	}
	wantNext(t, ln, "after")
	wantNext(t, ln, "1 events did not get through")
}

// Cutting a message encodes the event a few times, not once for each small
// step: a service could keep PID 1 busy with such lines.
func TestFitEventCost(t *testing.T) {
	msg := strings.Repeat("\x01", 81*1024) + strings.Repeat("x", MaxMessageLen-81*1024)
	evt := &Event{Msg: msg, Prio: PriorityInfo, Ts: 1}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fitEvent(evt)
	runtime.ReadMemStats(&after)
	if len(evt.Msg) == len(msg) {
		t.Fatal("not cut")
	}
	// One encoding allocates a few times its size while it grows.
	if n := after.TotalAlloc - before.TotalAlloc; n > 64*MaxEventSize {
		t.Errorf("%d MB allocated for one message", n>>20)
	}
}
