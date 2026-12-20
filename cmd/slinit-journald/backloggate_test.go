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
