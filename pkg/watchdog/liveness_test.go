package watchdog

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

// Run pinged by its own clock, whatever the main loop did: a slinit whose
// loop hung was kept up, and dead, for ever by its own watchdog.
func TestRunStopsFeedingForAHungLoop(t *testing.T) {
	old := stallLimit
	stallLimit = 50 * time.Millisecond
	t.Cleanup(func() { stallLimit = old })

	f, path := newTestFeeder(t, 10*time.Millisecond)
	defer f.Close()
	var asked, seen atomic.Uint64
	var hung, stopped atomic.Bool
	f.Probe = func() (uint64, bool) {
		asked.Add(1)
		if !hung.Load() {
			seen.Add(1)
		}
		return seen.Load(), !stopped.Load()
	}
	stalls := make(chan struct{}, 16)
	f.OnStall = func() { stalls <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go f.Run(ctx)

	// askedMore waits until Run has been through n more ticks.
	askedMore := func(n uint64) {
		t.Helper()
		want, deadline := asked.Load()+n, time.Now().Add(10*time.Second)
		for asked.Load() < want {
			if time.Now().After(deadline) {
				t.Fatal("Run does not ask the loop for a sign of life")
			}
			time.Sleep(time.Millisecond)
		}
	}
	size := func() int64 {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return st.Size()
	}

	askedMore(10)
	if size() == 0 || len(stalls) != 0 {
		t.Fatalf("live loop: %d pings, %d stalls reported", size(), len(stalls))
	}

	hung.Store(true)
	select {
	case <-stalls:
	case <-time.After(10 * time.Second):
		t.Fatal("the stall was not reported")
	}
	before := size()
	askedMore(10)
	if n := size() - before; n != 0 {
		t.Errorf("%d pings with the loop hung", n)
	}
	if len(stalls) != 0 {
		t.Error("one stall was reported twice")
	}

	// A loop that is not running (a boot-failure menu) is not judged.
	stopped.Store(true)
	askedMore(3)
	if size() == before {
		t.Error("not fed while no loop runs")
	}
	stopped.Store(false)
	hung.Store(false)
	askedMore(3)
	before = size()
	askedMore(3)
	if size() == before {
		t.Error("not fed after the loop came back")
	}
}
