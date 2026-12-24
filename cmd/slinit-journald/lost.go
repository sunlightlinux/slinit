package main

import (
	"fmt"
	"os"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
	"github.com/sunlightlinux/slinit/pkg/journald"
)

// How often at most the journal, and stderr, are told that events were not
// stored. What stderr gets may come back as an event.
const (
	lostNoteInterval = time.Second
	lostWarnInterval = time.Minute
)

// lostEvents counts the events the sink did not store, until the journal
// says so.
type lostEvents struct {
	n      uint64
	err    error     // why, the last time
	seen   uint64    // of the inner sink's write errors, those in n
	noted  time.Time // the last note in the journal, or attempt at one
	warned time.Time // the last line on stderr
}

// warnLost writes a line on stderr; a test changes it.
var warnLost = func(s string) { fmt.Fprintln(os.Stderr, "slinit-journald: "+s) }

// writeErrs is how many events the inner sink says it did not store. The
// jsonl one writes in batches: a write that fails loses the events before
// the one it is reported for, or comes from the delayed flush.
func (g *guardedSink) writeErrs() (n uint64, ok bool) {
	s, ok := g.inner.(interface{ Stats() (written, errs uint64) })
	if ok {
		_, n = s.Stats()
	}
	return n, ok
}

// countLost takes in what the inner sink lost in the call that returned err.
// Caller holds g.mu.
func (g *guardedSink) countLost(err error) {
	n, ok := g.writeErrs()
	if !ok {
		if n = g.lost.seen; err != nil {
			n++
		}
	}
	if n == g.lost.seen {
		return
	}
	first := g.lost.n == 0
	g.lost.n += n - g.lost.seen
	g.lost.seen = n
	if err != nil {
		g.lost.err = err
	}
	if first && (g.lost.warned.IsZero() || time.Since(g.lost.warned) >= lostWarnInterval) {
		g.lost.warned = time.Now()
		warnLost(fmt.Sprintf("WARN cannot store events: %v", g.lost.err))
	}
}

// noteLost stores a warning that events are missing, once the sink takes
// events again, so that the gap in the journal is visible. The count starts
// again only when the warning is on the disk. Caller holds g.mu.
func (g *guardedSink) noteLost() {
	if g.lost.n == 0 || !g.lost.noted.IsZero() && time.Since(g.lost.noted) < lostNoteInterval {
		return
	}
	g.lost.noted = time.Now()
	flush := func() error {
		if s, ok := g.inner.(interface{ Flush() error }); ok {
			return s.Flush()
		}
		return nil
	}
	// What waits to be written first: if it is lost, it counts.
	err := flush()
	g.countLost(err)
	if err != nil {
		return
	}
	evt := &journal.Event{
		Msg:              fmt.Sprintf("%d events may not have been stored: %v", g.lost.n, g.lost.err),
		Prio:             journal.PriorityWarning,
		SyslogIdentifier: "slinit-journald",
		Transport:        journal.TransportDriver,
		Pid:              os.Getpid(),
		Uid:              os.Getuid(),
		Gid:              os.Getgid(),
		Namespace:        g.namespace,
	}
	evt.Now()
	evt.BootID, evt.MachineID, evt.Hostname = journal.CachedIDs()
	if err = g.inner.Handle(evt); err == nil {
		err = flush()
	}
	if err != nil {
		if n, ok := g.writeErrs(); ok {
			g.lost.seen = n // the warning itself is not an event lost
		}
		return
	}
	g.lost.n, g.lost.err = 0, nil
}

// setInner makes a newly opened sink the current one. Caller holds g.mu.
func (g *guardedSink) setInner(s journald.Sink, dir string) {
	g.inner, g.currentDir, g.lost.seen = s, dir, 0
}
