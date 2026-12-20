package shutdown

import (
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// shortLateWrites makes a write that hangs be given up at once, and
// forgets one left behind when the test ends.
func shortLateWrites(t *testing.T) {
	t.Helper()
	origTail, origClock, origPersist, origWrite := journalTailTimeout, clockWriteTimeout, persistJournalTail, writeClockFunc
	t.Cleanup(func() {
		journalTailTimeout, clockWriteTimeout, persistJournalTail, writeClockFunc = origTail, origClock, origPersist, origWrite
		lateWriteStuck.Store(false)
	})
	journalTailTimeout, clockWriteTimeout = 10*time.Millisecond, 10*time.Millisecond
}

// The journal's tail and the clock timestamp are on /var. A write to a
// file system that does not answer does not return, and the shutdown
// waited for it for ever, before the unmounts and the reboot call.
func TestAWriteThatHangsDoesNotHoldTheShutdown(t *testing.T) {
	for _, c := range []struct {
		name        string
		tail, clock bool
		run         func()
	}{
		{"journal tail", true, false, func() { Execute(service.ShutdownReboot, testLogger()) }},
		{"clock timestamp", false, true, func() { Execute(service.ShutdownReboot, testLogger()) }},
		{"clock timestamp, forced", false, true, func() { ExecuteForce(service.ShutdownReboot, testLogger()) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			shortLateWrites(t)
			release := make(chan struct{})
			t.Cleanup(func() { close(release) })
			persistJournalTail = func(*logging.Logger) {
				if c.tail {
					<-release
				}
			}
			writeClockFunc = func() error {
				if c.clock {
					<-release
				}
				return nil
			}
			// Fatal with "no end reached" if the reboot call never comes.
			rebootEnd(t, func(int) error { return nil }, c.run)
		})
	}
}
