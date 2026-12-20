package main

import (
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// backlogGateMax is how many events the gate holds. Past it the receiver
// waits, and the socket fills up, as it does behind a slow disk. The same
// past backlogGateMaxBytes of text in them.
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
	bytes   int // eventSize of the held ones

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
		g.bytes += eventSize(e)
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

// eventSize is about what e holds in memory.
func eventSize(e *journal.Event) int {
	n := 512 + len(e.Msg) + len(e.SyslogIdentifier) + len(e.Cmdline) + len(e.Exe)
	for k, v := range e.Fields {
		n += len(k) + len(v) + 32
	}
	return n
}

// backlogGateRounds is how often open lets more events in while it stores
// the ones it had. If they come faster than that, it stores the last ones
// with the gate shut: the daemon must get on with its start.
const backlogGateRounds = 16

// open stores what was held and lets everything after it through. What
// arrives meanwhile is held in its turn, so that a slow disk does not stop
// the receiver and fill the socket. backlog is what PID 1 sent, whether it
// was stored now or was on disk already. It returns how many held events the
// sink refused, and the last error.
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
	for round := 0; len(g.held) > 0; round++ {
		batch := slices.DeleteFunc(g.held, g.duplicate)
		g.held, g.bytes = nil, 0
		shut := round >= backlogGateRounds
		if !shut {
			g.opened.Broadcast() // there is room again
			g.mu.Unlock()
		}
		for _, e := range batch {
			if herr := g.Sink.Handle(e); herr != nil {
				failed, err = failed+1, herr
			}
		}
		if !shut {
			g.mu.Lock()
		}
	}
	g.holding = false
	g.opened.Broadcast()
	return failed, err
}

// replaySink remembers which events of the backlog the sink refused. It may
// have stored one all the same, when only the fsync or a rotation after it
// failed.
type replaySink struct {
	journald.Sink
	refused map[*journal.Event]bool
	err     error // the last one
}

func (r *replaySink) Handle(e *journal.Event) error {
	err := r.Sink.Handle(e)
	if err != nil {
		if r.refused == nil {
			r.refused = map[*journal.Event]bool{}
		}
		r.refused[e], r.err = true, err
	}
	return err
}

// stored returns the backlog without what was refused: one of those that
// comes on the socket too is tried again. At worst it is there twice.
func (r *replaySink) stored(backlog []*journal.Event) []*journal.Event {
	return slices.DeleteFunc(backlog, func(e *journal.Event) bool { return r.refused[e] })
}
