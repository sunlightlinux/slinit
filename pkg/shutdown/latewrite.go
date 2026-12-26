package shutdown

import (
	"sync/atomic"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/internal/unixsock"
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

// lateWriteStuck is set once a write, or a close, was left behind: its thread may be in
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

// stateWriteTimeout is what the files slinit keeps while it runs, the
// records of persistent timers and the pins, get to reach the disk before an
// exec. A var for tests.
var stateWriteTimeout = 5 * time.Second

// SettleForExec waits, for a limited time, for the writes and closes of this process
// that are still under way, and returns an error when one does not end: an
// execve would wait for its thread for good. For the exec of a switch-root;
// SoftReboot and Execute do the same on their own. What SetBeforeExec's
// function closes may be closed when an error is returned, too.
func SettleForExec(logger *logging.Logger) error {
	flushQueuedUtmp(logger)
	settleUtmpWrites(logger)
	settleStateWrites(logger)
	if lateWriteStuck.Load() {
		return errLateWrite
	}
	beforeExec()
	// Not settleCloses: after its short limit there is a reboot instead of
	// the exec, here there is no boot. And one that ends later is no reason
	// to refuse the next switch-root.
	if !unixsock.Settle(switchCloseWait) {
		logger.Error("Closing files: not done after %v, the switch ends here", switchCloseWait)
		return errLateWrite
	}
	return nil
}

// switchCloseWait is what the closes get before the exec of a switch-root. A
// var for tests.
var switchCloseWait = 30 * time.Second

// beforeExec closes what an execve would close itself: see SetBeforeExec.
var beforeExec = func() {}

// SetBeforeExec installs the function that closes, without waiting for it,
// what this process has open and an execve would close.
func SetBeforeExec(fn func()) { beforeExec = fn }

// carryFDs leaves open, over the exec of a soft reboot, what the new image
// is to have, and returns the number that tells it: see SetCarryFDs.
var carryFDs = func() int { return -1 }

// SetCarryFDs installs the function that prepares the stored descriptors
// for the next slinit (process.CarryFDs) and returns the number for its
// --stored-fds, -1 for none. SoftReboot calls it, right before what
// SetBeforeExec installed.
func SetCarryFDs(fn func() int) { carryFDs = fn }

// closeWait is what those closes get before the exec. A var for tests.
var closeWait = 2 * time.Second

// settleCloses waits, before an exec, for the closes unixsock has under way,
// and sets lateWriteStuck when one does not end.
func settleCloses(logger *logging.Logger) {
	if !lateWriteStuck.Load() && !unixsock.Settle(closeWait) {
		lateWriteStuck.Store(true)
		logger.Error("Closing files: not done after %v, going on beside it", closeWait)
	}
}

// settleStateWrites looks, before an exec, for a write to one of those files
// that is still under way (statefile.Begin), and sets lateWriteStuck for one
// that does not end. A connection or a timer started it on a thread of its
// own, and nothing in the shutdown waited for it.
func settleStateWrites(logger *logging.Logger) {
	if !lateWriteStuck.Load() && !statefile.Settle(stateWriteTimeout) {
		lateWriteStuck.Store(true)
		logger.Error("Writing the record of a timer, a pin or an enable: not done after %v, going on beside it", stateWriteTimeout)
	}
}
