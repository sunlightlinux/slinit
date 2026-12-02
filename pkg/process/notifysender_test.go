package process

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// A credentials pid the pidfd contradicts is a forged sender (CAP_SYS_ADMIN
// can set SCM_CREDENTIALS' pid): the message is dropped.
func TestNotifySender(t *testing.T) {
	for _, c := range []struct {
		cred, pidfd, want int
		ok                bool
	}{
		{100, 0, 100, true},   // no pidfd: the credentials
		{100, 100, 100, true}, // both agree
		{0, 100, 100, true},   // no credentials: the pidfd
		{100, 200, 0, false},  // forged credentials
	} {
		got, ok := notifySender(c.cred, c.pidfd)
		if got != c.want || ok != c.ok {
			t.Errorf("notifySender(%d, %d) = %d %v, want %d %v", c.cred, c.pidfd, got, ok, c.want, c.ok)
		}
	}
}

func TestPidfdPid(t *testing.T) {
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		t.Skipf("pidfd_open: %v", err)
	}
	defer unix.Close(fd)
	if got := pidfdPid(fd); got != os.Getpid() {
		t.Errorf("pidfdPid = %d, want %d", got, os.Getpid())
	}
	if got := pidfdPid(-1); got != 0 {
		t.Errorf("pidfdPid(-1) = %d, want 0", got)
	}
}
