package process

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// Descriptors that came from another process, with an sd_notify message.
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

// maxPendingCloses is how many closes of one FDCloser may be waiting
// before its user takes no more descriptors (Busy): each holds a thread.
const maxPendingCloses = 64

// FDCloser closes descriptors that came from another process without
// making its caller wait. The zero value is ready to use.
type FDCloser struct{ pending atomic.Int32 }

// Close closes f, in the background unless it is sure not to wait.
func (c *FDCloser) Close(f *os.File) {
	if f == nil {
		return
	}
	c.run(int(f.Fd()), func() { f.Close() })
}

func (c *FDCloser) run(fd int, closeFD func()) {
	// A pipe never waits, and it is what sd_notify_barrier() sends and
	// waits for the close of.
	if isPipe(fd) {
		closeFD()
		return
	}
	// Without SO_LINGER a socket's close does not wait for its data, which
	// the kernel goes on sending. A service that still holds the socket
	// loses the wait in its own close; a thread of PID 1 held for hours
	// is worse. ENOTSOCK for anything else.
	if l, err := unix.GetsockoptLinger(fd, unix.SOL_SOCKET, unix.SO_LINGER); err == nil && l.Onoff != 0 && l.Linger != 0 {
		_ = unix.SetsockoptLinger(fd, unix.SOL_SOCKET, unix.SO_LINGER, &unix.Linger{})
	}
	c.pending.Add(1)
	crashguard.Go("process.FDCloser", func() {
		defer c.pending.Add(-1)
		closeFD()
	})
}

// Busy reports whether maxPendingCloses closes are still waiting after a
// moment's grace.
func (c *FDCloser) Busy() bool {
	for i := 0; c.pending.Load() >= maxPendingCloses; i++ {
		if i == 20 {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return false
}

func isPipe(fd int) bool {
	_, err := unix.FcntlInt(uintptr(fd), unix.F_GETPIPE_SZ, 0)
	return err == nil
}

// foreignFile makes an *os.File of a received descriptor, which it takes
// over, keeping it out of the runtime's epoll instance. os.NewFile decides
// that by the descriptor's O_NONBLOCK, which is shared with the sender and
// not slinit's to change: so the File is made of an eventfd in blocking
// mode, whose number the descriptor then takes. On an error (no
// descriptor left) fd is closed.
func (c *FDCloser) foreignFile(fd int) (*os.File, error) {
	closeFD := func() { unix.Close(fd) }
	slot, err := unix.Eventfd(0, unix.EFD_CLOEXEC)
	if err != nil {
		c.run(fd, closeFD)
		return nil, err
	}
	f := os.NewFile(uintptr(slot), fmt.Sprintf("fdstore-%d", slot))
	if err := unix.Dup3(fd, slot, unix.O_CLOEXEC); err != nil {
		f.Close()
		c.run(fd, closeFD)
		return nil, err
	}
	// f refers to the same file, so this is not the last close, the only
	// one a socket can wait in.
	if _, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); err == nil {
		closeFD()
	} else {
		c.run(fd, closeFD)
	}
	return f, nil
}

// sameFile reports whether two descriptors are one open file, as two
// copies of a descriptor are; false when the kernel cannot tell.
func sameFile(a, b int) bool {
	const fDupfdQuery = 1024 + 3 // F_DUPFD_QUERY, Linux 6.10
	if r, err := unix.FcntlInt(uintptr(a), fDupfdQuery, b); err == nil {
		return r == 1
	}
	pid := uintptr(os.Getpid())
	const kcmpFile = 0
	r, _, errno := unix.Syscall6(unix.SYS_KCMP, pid, pid, kcmpFile, uintptr(a), uintptr(b), 0)
	return errno == 0 && r == 0
}
