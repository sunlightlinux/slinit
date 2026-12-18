package journal

import (
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// boottimeNanos returns CLOCK_BOOTTIME in nanoseconds: CLOCK_MONOTONIC
// plus the time the system spent suspended. It is 0 when the clock
// cannot be read, which an Event reads as "not known".
func boottimeNanos() int64 {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts); err != nil {
		return 0
	}
	return ts.Nano()
}

// Go reads CLOCK_REALTIME and CLOCK_MONOTONIC through the vDSO, but
// CLOCK_BOOTTIME takes a system call: four times the cost of stamping
// an event. CLOCK_BOOTTIME - CLOCK_MONOTONIC only changes while the
// system is suspended, and a suspend moves the wall clock against the
// monotonic one, so the difference is kept and read again when
//   - Ts - Mts moved by more than bootGapTolerance (a suspend, or a
//     step of the wall clock, which costs one extra read), or
//   - bootRefresh has passed on the monotonic clock: a suspend that
//     left the wall clock alone (a machine without a battery-backed
//     clock) is seen at most that late.
const (
	bootGapTolerance = 10 * time.Millisecond
	bootRefresh      = time.Second
)

type bootBase struct {
	gap int64 // Ts - Mts when the offset was read
	mts int64 // Mts when the offset was read
	off int64 // CLOCK_BOOTTIME - CLOCK_MONOTONIC
}

var (
	bootCache atomic.Pointer[bootBase]
	// readBoottime and nowMonotonic are seams for tests.
	readBoottime = boottimeNanos
	nowMonotonic = func() int64 { return monotonicAt(time.Now()) }
)

// boottimeAt returns CLOCK_BOOTTIME in nanoseconds for the event time
// ts / mts (wall clock and CLOCK_MONOTONIC, as setTime took them), or
// 0 when it cannot be read.
func boottimeAt(ts, mts int64) int64 {
	gap := ts - mts
	if b := bootCache.Load(); b != nil {
		d := gap - b.gap
		if d < 0 {
			d = -d
		}
		if age := mts - b.mts; age >= 0 && age < int64(bootRefresh) && d < int64(bootGapTolerance) {
			return mts + b.off
		}
	}
	m := nowMonotonic()
	bt := readBoottime()
	if bt == 0 {
		return 0
	}
	b := &bootBase{gap: gap, mts: mts, off: bt - m}
	bootCache.Store(b)
	return mts + b.off
}
