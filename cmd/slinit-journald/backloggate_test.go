package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

func wantMsgs(t *testing.T, s *collectSink, want ...string) {
	t.Helper()
	if got := msgs(s.got); !sameMsgs(got, want) {
		t.Errorf("stored %q, want %q", got, want)
	}
}

// What arrives during the replay is stored after the backlog, once.
func TestBacklogGateOrderAndDuplicates(t *testing.T) {
	sink := &collectSink{}
	g := newBacklogGate(sink)
	long := strings.Repeat("x", 1000)
	for _, e := range []*journal.Event{ev(2, "both"), ev(3, long+"end"), ev(4, "twin"), ev(4, "twin"), ev(5, "live")} {
		if err := g.Handle(e); err != nil {
			t.Fatal(err)
		}
	}
	wantMsgs(t, sink) // nothing before the backlog
	backlog := []*journal.Event{ev(1, "old"), ev(2, "both"), ev(3, long), ev(4, "twin"), ev(6, "late")}
	for _, e := range backlog {
		sink.Handle(e)
	}
	if n, err := g.open(backlog); n != 0 || err != nil {
		t.Errorf("open: %d, %v", n, err)
	}
	g.Handle(ev(6, "late")) // in the ring before the query, sent after it
	g.Handle(ev(6, "late")) // a second one is its own event
	g.Handle(ev(7+backlogGateLate, "later"))
	g.Handle(ev(1, "old")) // past the window nothing is compared
	wantMsgs(t, sink, "old", "both", long, "twin", "late", "twin", "live", "late", "later", "old")
	if g.inBacklog != nil {
		t.Error("the backlog's keys are kept for good")
	}
}

type refusingSink struct{ collectSink }

func (*refusingSink) Handle(*journal.Event) error { return errors.New("full") }

func TestBacklogGateReportsRefused(t *testing.T) {
	g := newBacklogGate(&refusingSink{})
	g.Handle(ev(1, "a"))
	g.Handle(ev(2, "b"))
	if n, err := g.open(nil); n != 2 || err == nil {
		t.Errorf("open: %d, %v; want both reported", n, err)
	}
}

// A full gate makes the receiver wait and loses nothing.
func TestBacklogGateFull(t *testing.T) {
	sink := &collectSink{}
	g := newBacklogGate(sink)
	for i := range backlogGateMax {
		g.Handle(ev(int64(i), "e"))
	}
	done := make(chan struct{})
	go func() { g.Handle(ev(backlogGateMax, "last")); close(done) }()
	select {
	case <-done:
		t.Fatal("a full gate took another event")
	case <-time.After(50 * time.Millisecond):
	}
	g.open(nil)
	<-done
	if n := len(sink.got); n != backlogGateMax+1 || sink.got[n-1].Msg != "last" {
		t.Errorf("stored %d events, the last %v", n, fmt.Sprint(sink.got[n-1].Msg))
	}
}

func TestBacklogGateFullOfBytes(t *testing.T) {
	sink := &collectSink{}
	g := newBacklogGate(sink)
	g.Handle(ev(1, strings.Repeat("x", backlogGateMaxBytes)))
	done := make(chan struct{})
	go func() { g.Handle(ev(2, "last")); close(done) }()
	select {
	case <-done:
		t.Fatal("a full gate took another event")
	case <-time.After(50 * time.Millisecond):
	}
	g.open(nil)
	<-done
	if n := len(sink.got); n != 2 {
		t.Errorf("stored %d events, want 2", n)
	}
}

// Large fields count too, not only the message.
func TestBacklogGateCountsFields(t *testing.T) {
	e := ev(1, "m")
	e.Fields = map[string]string{"A": strings.Repeat("x", 1000)}
	if n := eventSize(e); n < 1000 {
		t.Errorf("eventSize = %d, want the field counted", n)
	}
}

// slowSink lets the test act while the gate stores something.
type slowSink struct {
	collectSink
	during func(*journal.Event)
}

func (s *slowSink) Handle(e *journal.Event) error {
	if s.during != nil {
		s.during(e)
	}
	return s.collectSink.Handle(e)
}

// While a slow disk takes what was held, the receiver goes on, in order.
func TestBacklogGateTakesMoreWhileOpening(t *testing.T) {
	sink := &slowSink{}
	g := newBacklogGate(sink)
	g.Handle(ev(1, "first"))
	sink.during = func(e *journal.Event) {
		if e.Msg != "first" {
			return
		}
		done := make(chan struct{})
		go func() { g.Handle(ev(2, "meanwhile")); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the receiver waits for the disk")
		}
	}
	g.open(nil)
	g.Handle(ev(3, "after"))
	wantMsgs(t, &sink.collectSink, "first", "meanwhile", "after")
}

// Events that never stop coming do not keep the gate from opening.
func TestBacklogGateOpensUnderLoad(t *testing.T) {
	sink := &slowSink{}
	g := newBacklogGate(sink)
	n := 0
	sink.during = func(*journal.Event) {
		if n++; n > 1000 || !g.mu.TryLock() {
			return // shut: the receiver would wait
		}
		g.mu.Unlock()
		g.Handle(ev(int64(n), "more"))
	}
	g.Handle(ev(0, "first"))
	g.open(nil)
	if n > 1000 || g.holding || len(g.held) != 0 {
		t.Errorf("after %d events: holding %v, %d held", n, g.holding, len(g.held))
	}
}

// onceSink refuses the first event.
type onceSink struct {
	collectSink
	refused bool
}

func (s *onceSink) Handle(e *journal.Event) error {
	if !s.refused {
		s.refused = true
		return errors.New("full")
	}
	return s.collectSink.Handle(e)
}

// What the sink refused from the backlog is stored if it came live too.
func TestRefusedBacklogEventTriedAgain(t *testing.T) {
	sink := &onceSink{}
	g := newBacklogGate(sink)
	g.Handle(ev(1, "a"))
	g.Handle(ev(2, "b"))
	r := &replaySink{Sink: sink}
	backlog := []*journal.Event{ev(1, "a"), ev(2, "b")}
	for _, e := range backlog {
		r.Handle(e)
	}
	if len(r.refused) != 1 || r.err == nil {
		t.Errorf("refused %d, %v; want one", len(r.refused), r.err)
	}
	g.open(r.stored(backlog))
	wantMsgs(t, &sink.collectSink, "b", "a")
}
