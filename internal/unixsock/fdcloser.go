package unixsock

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// Descriptors that came from another process, with a message on a socket.
// slinit did not open them, so it does not know what its system calls on
// them do:
//
//   - close(2) can wait as long as whoever made the file likes: the last
//     close of a TCP socket with unsent data and SO_LINGER, any close of a
//     file on a FUSE or network file system that does not answer. systemd
//     closes such descriptors in a process of its own (asynchronous_close).
//   - epoll_ctl(2), which os.NewFile calls for a descriptor in
//     non-blocking mode, asks a FUSE file system too, and inside the Go
//     runtime, where a call that waits holds up the whole process. For a
//     socket it makes the runtime wake up for all the service's traffic.

// MaxPendingCloses is how many closes of one FDCloser may be waiting
// before its user takes no more descriptors (Busy): each holds a thread.
const MaxPendingCloses = 64

// FDCloser closes descriptors that came from another process without
// making its caller wait. The zero value is ready to use.
type FDCloser struct {
	pending atomic.Int32
	busy    atomic.Bool
}

// Close closes f, in the background unless it is sure not to wait.
func (c *FDCloser) Close(f *os.File) {
	if f == nil {
		return
	}
	c.run(int(f.Fd()), func() { f.Close() })
}

// CloseFD is Close for a bare descriptor.
func (c *FDCloser) CloseFD(fd int) {
	c.run(fd, func() { unix.Close(fd) })
}

// AddPending counts n closes that do not end (n < 0: that have), for the
// tests of what reads Busy.
func (c *FDCloser) AddPending(n int) { c.pending.Add(int32(n)) }

func (c *FDCloser) run(fd int, closeFD func()) {
	// A pipe never waits, and it is what sd_notify_barrier() sends and
	// waits for the close of.
	if isPipe(fd) {
		closeFD()
		return
	}
	// SO_LINGER is left as it is: it belongs to the socket, which the
	// sender, or the process a stored one was handed to, may be using.
	c.pending.Add(1)
	crashguard.Go("process.FDCloser", func() {
		defer c.pending.Add(-1)
		closeFD()
	})
}

// Busy reports whether MaxPendingCloses closes are waiting, and were still
// after a moment's grace: a burst is not refused.
func (c *FDCloser) Busy() bool {
	for i := 0; c.pending.Load() >= MaxPendingCloses; i++ {
		if i == 20 || c.busy.Load() {
			c.busy.Store(true)
			return true
		}
		time.Sleep(time.Millisecond)
	}
	c.busy.Store(false)
	return false
}

func isPipe(fd int) bool {
	_, err := unix.FcntlInt(uintptr(fd), unix.F_GETPIPE_SZ, 0)
	return err == nil
}

// File makes an *os.File of a received descriptor, which it takes
// over, keeping it out of the runtime's epoll instance. os.NewFile decides
// that by the descriptor's O_NONBLOCK, which is shared with the sender and
// not slinit's to change: so the File is made of an eventfd in blocking
// mode, whose number the descriptor then takes. On an error (no
// descriptor left) fd is closed.
func (c *FDCloser) File(fd int) (*os.File, error) {
	slot, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		c.CloseFD(fd)
		return nil, err
	}
	f := os.NewFile(uintptr(slot), fmt.Sprintf("fdstore-%d", slot))
	if err := unix.Dup3(fd, slot, unix.O_CLOEXEC); err != nil {
		f.Close()
		c.CloseFD(fd)
		return nil, err
	}
	// f refers to the same file, so this is not the last close, the only
	// one a socket can wait in.
	if _, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); err == nil {
		unix.Close(fd)
	} else {
		c.CloseFD(fd)
	}
	return f, nil
}
