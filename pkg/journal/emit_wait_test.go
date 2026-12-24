package journal

import (
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// With a listener that takes nothing a send waits for its own time, however
// many others come after it: each set the deadline for all of them.
func TestEmitWaitsNoLongerForOthers(t *testing.T) {
	if err := InitIDs("h"); err != nil {
		t.Skip(err)
	}
	path := filepath.Join(t.TempDir(), "ev.sock")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	e := NewEmitter(nil, path)
	defer e.Close()
	const others = 100
	best := time.Hour // of three: a loaded machine makes one of them late
	for range 3 {
		e.stalledSince.Store(0)
		for e.Emit(benchStateEvent()) == nil { // until the queue is full
		}
		e.stalledSince.Store(0) // as with a listener that has only just stopped
		var wg sync.WaitGroup
		first := make(chan time.Duration, 1)
		wg.Go(func() {
			at := time.Now()
			_ = e.Emit(benchStateEvent())
			first <- time.Since(at)
		})
		for i := range others { // one each quarter of its time
			wg.Go(func() {
				time.Sleep(time.Duration(i) * emitSendTimeout / 4)
				e.stalledSince.Store(0)
				_ = e.Emit(benchStateEvent())
			})
		}
		best = min(best, <-first)
		wg.Wait()
	}
	if best > 10*emitSendTimeout {
		t.Errorf("a send waited %v, with %v as its limit", best, emitSendTimeout)
	}
}
