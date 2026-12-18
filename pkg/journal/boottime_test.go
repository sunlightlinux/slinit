package journal

import (
	"testing"
	"time"
)

func fakeBoot(t *testing.T) (reads *int, setMono func(int64), setBoot func(int64)) {
	t.Helper()
	var mono, boot int64
	n := 0
	oldR, oldM := readBoottime, nowMonotonic
	bootCache.Store(nil)
	readBoottime = func() int64 { n++; return boot }
	nowMonotonic = func() int64 { return mono }
	t.Cleanup(func() { readBoottime, nowMonotonic = oldR, oldM; bootCache.Store(nil) })
	return &n, func(v int64) { mono = v }, func(v int64) { boot = v }
}

// A suspend moves the wall clock against the monotonic one: the next
// stamp must see it at once, not at the next refresh.
func TestBoottimeSeesSuspend(t *testing.T) {
	reads, setMono, setBoot := fakeBoot(t)
	const s = int64(time.Second)
	wall := int64(1_700_000_000) * s
	setMono(100 * s)
	setBoot(100 * s)
	if got := boottimeAt(wall+100*s, 100*s); got != 100*s {
		t.Fatalf("before suspend: %d", got)
	}
	// 0.1 s later, same offset: no new read.
	if got := boottimeAt(wall+100*s+s/10, 100*s+s/10); got != 100*s+s/10 || *reads != 1 {
		t.Fatalf("cached: got %d reads %d", got, *reads)
	}
	// Suspended 3600 s: wall +3600, mono +0.2, boot +3600.2
	setMono(100*s + s/5)
	setBoot(3700*s + s/5)
	got := boottimeAt(wall+3700*s+s/5, 100*s+s/5)
	if want := 3700*s + s/5; got != want {
		t.Fatalf("after suspend: got %d want %d", got, want)
	}
}

// Without a wall-clock jump the offset is read again after bootRefresh.
func TestBoottimeRefreshesWithoutWallJump(t *testing.T) {
	reads, setMono, setBoot := fakeBoot(t)
	const s = int64(time.Second)
	setMono(10 * s)
	setBoot(10 * s)
	boottimeAt(1000*s+10*s, 10*s)
	setMono(12 * s)
	setBoot(112 * s) // suspended 100 s; wall clock frozen: gap unchanged
	if got := boottimeAt(1000*s+10*s, 12*s); got != 112*s || *reads != 2 {
		t.Fatalf("got %d reads %d", got, *reads)
	}
}

func TestBoottimeUnreadableIsUnknown(t *testing.T) {
	_, _, setBoot := fakeBoot(t)
	setBoot(0)
	if got := boottimeAt(5, 5); got != 0 {
		t.Fatalf("got %d", got)
	}
}

func TestSetTimeRealClockIsBoottime(t *testing.T) {
	bootCache.Store(nil)
	var e Event
	e.Now()
	if e.Bts < e.Mts || e.Bts-e.Mts > int64(30*24*time.Hour) {
		t.Fatalf("Bts %d vs Mts %d", e.Bts, e.Mts)
	}
	if d := boottimeNanos() - e.Bts; d < 0 || d > int64(time.Second) {
		t.Fatalf("Bts off from CLOCK_BOOTTIME by %d ns", d)
	}
}
