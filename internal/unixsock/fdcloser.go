package unixsock

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

// Descriptors that came from another process, with a message on a socket.
// slinit did not open them, so it does not know how long its system calls on
// them take. A close is made in the background, and os.NewFile, which would
// give the descriptor to the runtime's epoll instance, is kept from that
// (File). Reader and CloseWithin are for those that are closed with a message
// or a socket.

// MaxPendingCloses is how many closes of one FDCloser may be waiting
// before its user takes no more descriptors (Busy).
const MaxPendingCloses = 64

// maxCloseThreads is how many of them are under way at once; the others wait
// for their turn. All closers together have receivedCloses' threads.
const maxCloseThreads = 16

// FDCloser closes descriptors that came from another process without
// making its caller wait. The zero value is ready to use.
type FDCloser struct {
	pending atomic.Int32
	busy    atomic.Bool

	mu      sync.Mutex
	queue   []func()
	threads int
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

// Pending is how many closes wait or are under way.
func (c *FDCloser) Pending() int { return int(c.pending.Load()) }

func (c *FDCloser) run(fd int, closeFD func()) {
	// A pipe never waits, and it is what sd_notify_barrier() sends and
	// waits for the close of.
	if isPipe(fd) {
		closeFD()
		return
	}
	// The file's own settings are left as they are: the sender, or the
	// process a stored one was handed to, may be using it.
	c.pending.Add(1)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queue = append(c.queue, closeFD)
	if c.threads < maxCloseThreads {
		c.threads++
		receivedCloses.run(c.closeQueued)
	}
}

func (c *FDCloser) closeQueued() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.queue) > 0 {
		closeFD := c.queue[0]
		c.queue[0] = nil
		c.queue = c.queue[1:]
		c.mu.Unlock()
		nudged(closeFD)
		c.pending.Add(-1)
		c.mu.Lock()
	}
	c.queue = nil
	c.threads--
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

// WaitForRoom waits until the closer is not Busy: for a user that cannot
// stop taking descriptors.
func (c *FDCloser) WaitForRoom() {
	for c.Busy() {
		time.Sleep(5 * time.Millisecond)
	}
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
	// f refers to the same file: for a socket this is not the last close.
	if _, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); err == nil {
		unix.Close(fd)
	} else {
		c.CloseFD(fd)
	}
	return f, nil
}
