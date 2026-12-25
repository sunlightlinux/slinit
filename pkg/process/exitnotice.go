package process

import (
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// ExitNotice tells when a process that is not slinit's child has exited,
// through a pidfd in the netpoller: nothing runs while the process does.
type ExitNotice struct {
	f    *os.File
	gone chan struct{}
}

// WatchExit returns a notice for pid. It fails with ErrNotAlive for a
// process that has exited, a zombie included, and otherwise where a pidfd
// cannot be had (no descriptor is free) or polled (a kernel before 5.3).
func WatchExit(pid int) (*ExitNotice, error) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err == unix.ESRCH {
		return nil, ErrNotAlive
	}
	if err != nil {
		return nil, err
	}
	f, err := pidfdFile(fd)
	if err != nil {
		return nil, err
	}
	n := &ExitNotice{f: f, gone: make(chan struct{})}
	crashguard.Go("process.WatchExit", func() {
		rc, err := f.SyscallConn()
		if err == nil {
			err = rc.Read(func(fd uintptr) bool { return pidfdReadable(int(fd)) })
		}
		_ = f.Close()
		if err == nil {
			close(n.gone)
		}
	})
	return n, nil
}

// Gone is closed when the process has exited.
func (n *ExitNotice) Gone() <-chan struct{} { return n.gone }

// Release ends the watch. Gone is not closed then, unless it was.
func (n *ExitNotice) Release() { _ = n.f.SetReadDeadline(time.Unix(1, 0)) }
