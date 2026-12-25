package main

import (
	"testing"
	"time"
)

// What a uevent told of is looked for once more later on, when the node may
// have been made; many uevents ask for one look, and those that came while
// it was arranged for another.
func TestUeventIsLookedAtAgainLater(t *testing.T) {
	prev := ueventLate
	ueventLate = 200 * time.Millisecond
	defer func() { ueventLate = prev }()
	looks := make(chan ueventHints, 10)
	look := func(h ueventHints) { looks <- h }
	var l lateLook
	l.after(ueventHints{removed: true}, look) // nothing to look for
	begun := time.Now()
	l.after(ueventHints{input: true}, look)
	for range 50 {
		l.after(ueventHints{graphics: true}, look)
	}
	for i, want := range []ueventHints{{input: true}, {graphics: true}} {
		select {
		case h := <-looks:
			if h != want {
				t.Errorf("look %d is for %+v, want %+v", i, h, want)
			}
			if d := time.Since(begun); d < time.Duration(i+1)*ueventLate {
				t.Errorf("look %d after %v", i, d)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("no look %d", i)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.armed {
		t.Error("a third look is arranged")
	}
}

// The listener asks for it.
func TestLateNodeIsSeen(t *testing.T) {
	prev := ueventLate
	ueventLate = 200 * time.Millisecond
	t.Cleanup(func() { ueventLate = prev })
	m := &manager{}
	first := masterDeviceSeen.next()
	ueventPipe(t, m)(kernelMsg("add", "drm", "MAJOR=226", "MINOR=0"))
	<-first
	select {
	case <-masterDeviceSeen.next():
	case <-time.After(20 * time.Second):
		t.Fatal("the card is not looked for again")
	}
}
