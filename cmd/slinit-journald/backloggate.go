package main

import (
	"strings"
	"sync"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// backlogGateMax is how many events the gate holds. Past it the receiver
// waits, and the socket fills up, as it does behind a slow disk. The same
// past backlogGateMaxBytes of messages.
const (
	backlogGateMax      = 16384
	backlogGateMaxBytes = 32 << 20
)

// backlogGate is the sink the receiver writes to. The events socket is
// bound before PID 1 is asked for its backlog, so that an event is in the
// backlog, or arrives on the socket, or both, but never in neither. Until
// the backlog is stored the gate keeps what arrives, so that the journal
// stays in order; then it stores that too, without what the backlog had.
type backlogGate struct {
	journald.Sink
	mu      sync.Mutex
	opened  *sync.Cond
	holding bool
	held    []*journal.Event
	bytes   int // of the held messages

	// inBacklog counts the backlog's events not seen on the socket yet.
	// PID 1 puts an event in its ring first and sends it after, so a copy
	// can come after the backlog was stored; newest+backlogGateLate is when
	// none can any more.
	inBacklog map[backlogKey]int
	newest    int64
}

// backlogGateLate is far more than PID 1 waits to send one event.
const backlogGateLate = int64(5 * time.Second)

type backlogKey struct {
	ts, mts   int64
	pid       int
	unit, msg string
}

// backlogKeyOf tells events apart. Only the start of the message counts: the
// end of a long one is cut from a backlog entry.
func backlogKeyOf(e *journal.Event) backlogKey {
	return backlogKey{e.Ts, e.Mts, e.Pid, e.Unit, e.Msg[:min(len(e.Msg), 256)]}
}

// newBacklogGate returns a gate in front of sink, holding until open.
func newBacklogGate(sink journald.Sink) *backlogGate {
	g := &backlogGate{Sink: sink, holding: true}
	g.opened = sync.NewCond(&g.mu)
	return g
}

func (g *backlogGate) Handle(e *journal.Event) error {
	g.mu.Lock()
	for g.holding && (len(g.held) >= backlogGateMax || g.bytes >= backlogGateMaxBytes) {
		g.opened.Wait()
	}
	if g.holding {
		g.held = append(g.held, e)
		g.bytes += len(e.Msg)
		g.mu.Unlock()
		return nil
	}
	dup := g.duplicate(e)
	g.mu.Unlock()
	if dup {
		return nil
	}
	return g.Sink.Handle(e)
}

// duplicate reports whether the backlog had e. Caller holds g.mu.
func (g *backlogGate) duplicate(e *journal.Event) bool {
	if g.inBacklog == nil {
		return false
	}
	if e.Mts > g.newest+backlogGateLate {
		g.inBacklog = nil
		return false
	}
	k := backlogKeyOf(e)
	if g.inBacklog[k] == 0 {
		return false
	}
	g.inBacklog[k]--
	return true
}

// open stores what was held and lets everything after it through. backlog is
// what PID 1 sent, whether it was stored now or was on disk already. It
// returns how many held events the sink refused, and the last error.
func (g *backlogGate) open(backlog []*journal.Event) (failed int, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(backlog) > 0 {
		g.inBacklog = make(map[backlogKey]int, len(backlog))
		for _, e := range backlog {
			k := backlogKeyOf(e)
			k.msg = strings.Clone(k.msg) // not the whole message with it
			g.inBacklog[k]++
			g.newest = max(g.newest, e.Mts)
		}
	}
	for _, e := range g.held {
		if g.duplicate(e) {
			continue
		}
		if herr := g.Sink.Handle(e); herr != nil {
			failed, err = failed+1, herr
		}
	}
	g.held, g.bytes, g.holding = nil, 0, false
	g.opened.Broadcast()
	return failed, err
}
