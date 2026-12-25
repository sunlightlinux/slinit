package unixsock

import (
	"errors"
	"net"
	"os"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// ErrReadHeld is returned by Reader.Recv for a message that was lost with
// what came with it. The next one can be read.
var ErrReadHeld = errors.New("a descriptor sent with a message does not close")

const (
	// apartWait is how long a receive on a thread of its own may take
	// before the reader goes on without it.
	apartWait = time.Second
	// maxHeldReads is how many a reader may leave behind; after that it
	// waits for one to end. maxApartReads is the number of all readers'
	// together, those not left behind included, above which none is.
	maxHeldReads  = 8
	maxApartReads = 64
)

// apartReads counts the receives under way on threads of their own.
var apartReads atomic.Int32

// Reader receives messages from a unix socket that other processes write
// to, for one goroutine, which descriptors sent with them never hold up.
//
// While Closer has room they are received like the message, for the caller
// to use or to hand to Closer. While it has none (Busy) they are not taken,
// the flags have MSG_CTRUNC, and the message is read on a thread that can be
// spared. After the last Recv, call Release.
type Reader struct {
	Closer *FDCloser
	// BusyOOB is how much of oob to use while Closer is busy: the room for
	// what the kernel puts before the descriptors, and no more.
	BusyOOB int
	// Recvmsg is unix.Recvmsg if nil; for the tests.
	Recvmsg func(fd int, p, oob []byte, flags int) (n, oobn, recvflags int, from unix.Sockaddr, err error)

	apart *apartReader
	held  atomic.Int32

	// The arguments and results of step, which is one function value for
	// all calls: Recv allocates nothing.
	stepFn  func(fd uintptr) bool
	p, oob  []byte
	n, oobn int
	flags   int
	err     error
}

// Recv waits for a message on conn and reads it into p and oob. An error for
// which Ended is true says that the connection is closed, or past its
// deadline.
func (r *Reader) Recv(conn syscall.RawConn, p, oob []byte) (n, oobn, flags int, err error) {
	if r.stepFn == nil {
		r.stepFn = r.step
	}
	r.p, r.oob = p, oob
	for {
		if err := conn.Read(r.stepFn); err != nil {
			return 0, 0, 0, err
		}
		if r.err != unix.EINTR {
			return max(r.n, 0), max(r.oobn, 0), r.flags, r.err
		}
	}
}

// Release ends the thread kept for Recv while Closer is busy.
func (r *Reader) Release() {
	if r.apart != nil {
		close(r.apart.ask)
		r.apart = nil
	}
}

// Ended reports whether an error of Recv says that the connection is closed,
// or past its deadline.
func Ended(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, os.ErrDeadlineExceeded)
}

// step makes one attempt; false makes the runtime wait for a message. Whether
// Closer is busy is asked each time: the wait can be long.
func (r *Reader) step(fd uintptr) bool {
	if r.Closer.Busy() {
		if r.recvApart(int(fd), r.oob[:min(r.BusyOOB, len(r.oob))]); r.err == unix.EAGAIN {
			r.Release() // no thread for as long as there is no message
		}
	} else {
		r.Release()
		r.n, r.oobn, r.flags, r.err = r.recvmsg(int(fd), r.p, r.oob)
	}
	if r.err == unix.EAGAIN {
		return false
	}
	received(int(fd))
	return true
}

func (r *Reader) recvmsg(fd int, p, oob []byte) (n, oobn, flags int, err error) {
	recv := r.Recvmsg
	if recv == nil {
		recv = unix.Recvmsg
	}
	n, oobn, flags, _, err = recv(fd, p, oob, unix.MSG_CMSG_CLOEXEC)
	return n, oobn, flags, err
}

// apartReader is a goroutine with a thread and buffers of its own, so that
// it can be left behind.
type apartReader struct {
	ask    chan int      // the descriptor to read from
	answer chan struct{} // the fields below are set
	left   atomic.Bool

	p, oob         []byte
	n, oobn, flags int
	err            error
}

func (r *Reader) recvApart(fd int, oob []byte) {
	a := r.apart
	if a == nil || len(a.p) != len(r.p) || len(a.oob) != len(oob) {
		r.Release()
		a = &apartReader{
			ask: make(chan int), answer: make(chan struct{}, 1),
			p: make([]byte, len(r.p)), oob: make([]byte, len(oob)),
		}
		r.apart = a
		crashguard.Go("unixsock.Reader", func() { a.serve(r) })
	}
	a.ask <- fd
	t := time.NewTimer(apartWait)
	defer t.Stop()
	for {
		select {
		case <-a.answer:
			r.n, r.oobn, r.flags, r.err = a.n, a.oobn, a.flags, a.err
			if r.err == nil {
				copy(r.p, a.p[:min(max(a.n, 0), len(a.p))])
				copy(oob, a.oob[:min(max(a.oobn, 0), len(a.oob))])
			}
			return
		case <-t.C:
			if r.held.Load() >= maxHeldReads || apartReads.Load() > maxApartReads {
				t.Reset(apartWait)
				continue
			}
			r.held.Add(1)
			a.left.Store(true)
			r.Release()
			r.n, r.oobn, r.flags, r.err = 0, 0, 0, ErrReadHeld
			return
		}
	}
}

func (a *apartReader) serve(r *Reader) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for fd := range a.ask {
		apartReads.Add(1)
		nudged(func() { a.n, a.oobn, a.flags, a.err = r.recvmsg(fd, a.p, a.oob) })
		apartReads.Add(-1)
		a.answer <- struct{}{}
	}
	if a.left.Load() {
		r.held.Add(-1)
	}
}
