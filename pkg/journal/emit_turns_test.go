package journal

import (
	"net"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Services that write more than the listener takes keep its queue full. A
// state event, emitted with the scheduling lock held, waited for a turn
// behind the lines of all of them. Waiting is counted in datagrams the
// listener reads meanwhile, not in time.
func TestEmitStateEventDoesNotQueueBehindLines(t *testing.T) {
	if err := InitIDs("h"); err != nil {
		t.Skip(err)
	}
	path := filepath.Join(t.TempDir(), "ev.sock")
	l, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	var read atomic.Int64
	var wg sync.WaitGroup
	wg.Go(func() {
		buf := make([]byte, 4096)
		for {
			if _, err := l.Read(buf); err != nil {
				return
			}
			read.Add(1)
			time.Sleep(20 * time.Microsecond) // the listener's work
		}
	})
	e := NewEmitter(nil, path)
	var stop atomic.Bool
	const services = 200
	for range services {
		wg.Go(func() {
			for !stop.Load() {
				_ = e.Emit(benchLogLineEvent([]byte("a line")))
			}
		})
	}
	for read.Load() < 2000 { // the queue is full by then
		time.Sleep(time.Millisecond)
	}
	var waits []int64
	for range 11 {
		before := read.Load()
		_ = e.Emit(benchStateEvent())
		waits = append(waits, read.Load()-before)
		time.Sleep(time.Millisecond)
	}
	stop.Store(true)
	l.Close()
	wg.Wait()
	e.Close()
	// Not the median: on a loaded machine the listener also reads while this
	// goroutine waits for a CPU. Behind the lines, every wait is a long one.
	slices.Sort(waits)
	if m := waits[2]; m > services/4 {
		t.Errorf("a state event waited for %d datagrams, the third shortest of %v", m, waits)
	}
}
