package shutdown

import (
	"sync/atomic"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/logging"
)

// The two files PID 1 itself writes on the way down, the journal's tail
// and the clock timestamp, are on /var. Where that is a file system whose
// server is gone, or a disk that no longer answers, a write to it does not
// return, and everything after it - the unmounts, the sync, the reboot
// call - never came. The sync and each unmount have their limits; these
// bound the writes.
var (
	journalTailTimeout = 30 * time.Second
	clockWriteTimeout  = 5 * time.Second
)

// lateWriteStuck is set once a write was left behind: its thread may be in
// a wait in the kernel that nothing ends, and an execve waits for every
// thread of the process to end. See continueInFreshImage and SoftReboot.
var lateWriteStuck atomic.Bool

// lateFileStuck is set with it when the write was one of those bounded here
// and not a record in utmp or wtmp, which may be on another file system.
var lateFileStuck atomic.Bool

// writeLate runs write, waiting at most limit for it. What it writes is
// worth less than the shutdown: past the limit it is left behind, and
// nothing more is written after it, most likely to the same file system.
func writeLate(what string, limit time.Duration, write func(), logger *logging.Logger) {
	if lateFileStuck.Load() {
		return
	}
	done := make(chan struct{})
	crashguard.Go("shutdown.writeLate", func() {
		write()
		close(done)
	})
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		lateFileStuck.Store(true)
		lateWriteStuck.Store(true)
		logger.Error("Writing %s: not done after %v, going on without it", what, limit)
	}
}

// writeJournalTail writes the part of the journal the journal daemon did
// not, if cmd/slinit has one (SetJournalTailPersister).
func writeJournalTail(logger *logging.Logger) {
	if persist := persistJournalTail; persist != nil {
		writeLate("the journal's last entries", journalTailTimeout, func() { persist(logger) }, logger)
	}
}

// saveClock saves the time for the next boot's clock guard.
func saveClock(logger *logging.Logger) {
	write := writeClockFunc
	writeLate("the clock timestamp", clockWriteTimeout, func() {
		if err := write(); err != nil {
			logger.Debug("Failed to save clock timestamp: %v", err)
		} else {
			logger.Debug("Clock timestamp saved for next boot")
		}
	}, logger)
}

// writeClockFunc is WriteClockTimestamp. For tests.
var writeClockFunc = WriteClockTimestamp
