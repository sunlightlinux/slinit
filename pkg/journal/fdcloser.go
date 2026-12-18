package journal

import (
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// Descriptors that came from another process, with a message on a socket.
// Nothing here opened them, so it is not known what close(2) on them does:
// it can wait as long as whoever made the file likes (the last close of a
// TCP socket with unsent data and SO_LINGER, any close of a file on a FUSE
// or network file system that does not answer). The reader of /dev/log
// runs in PID 1 and must not wait with it.

// maxPendingCloses is how many closes of one FDCloser may be waiting
// before its user takes no more descriptors (Busy): each holds a thread.
const maxPendingCloses = 64

// FDCloser closes descriptors that came from another process without
// making its caller wait. The zero value is ready to use.
type FDCloser struct {
	pending atomic.Int32
	busy    atomic.Bool
}

// CloseFD closes fd, in the background unless it is sure not to wait.
func (c *FDCloser) CloseFD(fd int) {
	// A pipe never waits.
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETPIPE_SZ, 0); err == nil {
		unix.Close(fd)
		return
	}
	// SO_LINGER is left as it is: it belongs to the socket, which the
	// sender may be using.
	c.pending.Add(1)
	go func() {
		defer c.pending.Add(-1)
		unix.Close(fd)
	}()
}

// Busy reports whether maxPendingCloses closes are waiting, and were still
// after a moment's grace: a burst is not refused.
func (c *FDCloser) Busy() bool {
	for i := 0; c.pending.Load() >= maxPendingCloses; i++ {
		if i == 20 || c.busy.Load() {
			c.busy.Store(true)
			return true
		}
		time.Sleep(time.Millisecond)
	}
	c.busy.Store(false)
	return false
}
