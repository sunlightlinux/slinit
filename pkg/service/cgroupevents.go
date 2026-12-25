package service

import (
	"os"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// cgroupFileWatch tells when the kernel changes one of a cgroup's event
// files (cgroup.events, memory.events), in the netpoller: with a timer
// each, a few hundred services kept slinit awake for nothing.
type cgroupFileWatch struct {
	f  *os.File
	ch chan struct{}
}

// watchCgroupFile watches path. nil if it is not there or cannot be watched,
// as a file that is not in a cgroup file system cannot.
func watchCgroupFile(path string) *cgroupFileWatch {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	rc, err := f.SyscallConn()
	if err != nil || f.SetReadDeadline(time.Time{}) != nil { // not in the netpoller
		f.Close()
		return nil
	}
	w := &cgroupFileWatch{f: f, ch: make(chan struct{}, 1)}
	w.ch <- struct{}{} // what changed before: to be looked at once
	crashguard.Go("service.watchCgroupFile", func() {
		defer close(w.ch)
		var buf [4096]byte
		for {
			gone := false
			err := rc.Read(func(fd uintptr) bool {
				p := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLPRI}}
				if n, err := unix.Poll(p, 0); err != nil || n == 0 {
					return err != nil && err != unix.EINTR
				}
				// The kernel reports a change until the file is read
				// again, which a removed cgroup's cannot be.
				_, rerr := unix.Pread(int(fd), buf[:], 0)
				gone = rerr != nil
				return true
			})
			if err != nil || gone {
				return
			}
			select {
			case w.ch <- struct{}{}:
			default: // not looked at yet
			}
		}
	})
	return w
}

// changes receives after each change, one or more, and is closed when the
// file can be read no more. (The kernel does not report the removal of the
// cgroup; slinit removes a service's when its run is over.) nil for no watch.
func (w *cgroupFileWatch) changes() <-chan struct{} {
	if w == nil {
		return nil
	}
	return w.ch
}

func (w *cgroupFileWatch) close() {
	if w != nil {
		w.f.Close()
	}
}
