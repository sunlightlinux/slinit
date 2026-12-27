// Package costtest measures, for tests, how the cost of some work grows
// with its size: a ratio of CPU times, not a limit in seconds, so that it
// says the same on a fast machine, a slow one and a loaded one.
package costtest

import (
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

// Time returns the CPU time the calling thread spends in f. Other work on
// the machine takes the thread off its CPU for as long as it likes without
// adding to it. f has to do its work on the calling goroutine: what it
// hands to another is not counted, and what it sleeps for is not either.
func Time(f func()) time.Duration {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	begin := threadCPU()
	f()
	return threadCPU() - begin
}

func threadCPU() time.Duration {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &ts); err != nil {
		panic(err)
	}
	return time.Duration(ts.Nano())
}

// Ratio is how many times more run(4*n) costs than run(n), each taken as
// its cheapest of several turns, the two in alternation. Linear work gives
// 4 or a little more, quadratic work 16. run returns the Time of the part
// that counts, without its setup.
//
// limit is what the caller accepts. While the ratio is above it more turns
// are taken: all of the first ones may have been disturbed (a busy sibling
// CPU, a cold cache). Work that grows too fast stays above it.
func Ratio(limit float64, n int, run func(n int) time.Duration) float64 {
	small, big := time.Duration(1<<62), time.Duration(1<<62)
	ratio := 0.0
	for turn := 0; turn < 7 || turn < 30 && ratio > limit; turn++ {
		runtime.GC() // so that neither pays for what came before it
		small = min(small, run(n))
		runtime.GC()
		big = min(big, run(4*n))
		ratio = float64(big) / float64(max(small, 1))
	}
	return ratio
}
