package shutdown

import (
	"testing"
	"time"
)

// /run/utmp and /var/log/wtmp are readable by every local user, and a
// reader may hold a shared fcntl lock on them for as long as it likes.
// glibc's pututxline and updwtmp then wait 10 s for the write lock, per
// record: Execute wrote one per logged-in session, plus the shutdown
// record, synchronously and before the kill-all that would have ended
// the reader. With the lock held, the shutdown stood still for 10 s per
// session per file (measured with the shipped utmp.LogoutAllUsers:
// 3 sessions, 30 s on utmp alone; see repro-utmp). The records are
// best-effort; the shutdown goes on without them once they take longer
// than utmpFlushTimeout, as it already does for the queued utmp writes.
func TestExecuteDoesNotWaitOnALockedUtmp(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	reached := make(chan struct{})
	go func() {
		runExecuteWithMocksHook(t, func() {
			logoutAllUsersFunc = func() int {
				<-release // the lock is never let go
				return 0
			}
		})
		close(reached)
	}()
	select {
	case <-reached:
	case <-time.After(utmpFlushTimeout + 5*time.Second):
		t.Fatal("Execute is still waiting on the utmp write; it never reached the reboot syscall")
	}
}
