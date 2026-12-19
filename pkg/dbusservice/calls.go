package dbusservice

import (
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// CallTracker counts the calls of some methods that a connection has read
// and not answered yet, so that a daemon told to stop can answer them
// first: the bus daemon does not deliver a call again, and the caller of
// one that was lost cannot tell whether it was carried out. A call counts
// from before it is dispatched until its answer has been written, or has
// failed to be.
type CallTracker struct {
	members map[string]bool

	mu   sync.Mutex
	n    int
	idle chan struct{} // closed when n is 0 again; nil while it is
}

// TrackCalls counts the calls of methods with these names, on any
// interface, that want an answer; with no name, the calls of every method.
func TrackCalls(members ...string) *CallTracker {
	t := &CallTracker{members: map[string]bool{}}
	for _, m := range members {
		t.members[m] = true
	}
	return t
}

// CloseReceivedFDs is the function of that name, for the one connection
// whose calls t counts: a connection has one set of interceptors.
func (t *CallTracker) CloseReceivedFDs() []dbus.ConnOption { return closeReceivedFDs(t) }

// Wait waits, at most d, until no counted call is without its answer, and
// reports whether that is so.
func (t *CallTracker) Wait(d time.Duration) bool {
	t.mu.Lock()
	idle := t.idle
	t.mu.Unlock()
	if idle == nil {
		return true
	}
	timer := time.NewTimer(max(d, 0))
	defer timer.Stop()
	select {
	case <-idle:
		return true
	case <-timer.C:
		return false
	}
}

func (t *CallTracker) add(member string) bool {
	if t == nil || len(t.members) > 0 && !t.members[member] {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.n++; t.n == 1 {
		t.idle = make(chan struct{})
	}
	return true
}

func (t *CallTracker) done() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.n--; t.n == 0 {
		close(t.idle)
		t.idle = nil
	}
}
