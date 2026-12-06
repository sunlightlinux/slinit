package main

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Two changes computed and queued without one lock across both could
// end on the older value: a lock taken computes "sleep", its release
// computes "" and queues it, and the take then queues "sleep" — the
// last PropertiesChanged says a lock is held that is gone.
func TestInhibitorPropertiesEndOnTheFinalValue(t *testing.T) {
	s := &sink{}
	m := emitTestManager(t, s)
	m.inhibitors = newInhibitRegistry()
	m.watchInhibitors()

	paused, resume := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	inhibitEmitHook = func() {
		// Only the first change pauses; sync.Once would hold the
		// second one back too.
		if first.CompareAndSwap(false, true) {
			close(paused)
			<-resume
		}
	}
	t.Cleanup(func() { inhibitEmitHook = nil })

	var c interface{ Close() error }
	done := make(chan struct{})
	go func() {
		cl, _, err := m.inhibitors.add("sleep", "x", "y", "block", 0, 1)
		if err != nil {
			t.Error(err)
		}
		c = cl
		close(done)
	}()
	<-paused // the take has computed "sleep" and not queued it
	// Release the lock the take registered; its change runs now.
	in := m.inhibitors.list()[0]
	released := make(chan struct{})
	go func() { m.inhibitors.remove(in.ID); close(released) }()
	// Let the release queue its value if nothing holds it back.
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) && len(s.sent()) == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	close(resume)
	<-done
	<-released
	if c != nil {
		c.Close()
	}
	waitUntil(t, 2*time.Second, "both changes", func() bool { return len(s.sent()) >= 2 })
	got := s.sent()
	if last := got[len(got)-1]; !strings.Contains(last, `BlockInhibited:""`) {
		t.Errorf("last PropertiesChanged %q, with no lock held", last)
	}
}
