package unixsock_test

import (
	"errors"
	"net"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

const limit = 20 * time.Second

func listen(t testing.TB) (*net.UnixConn, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "s")
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	return c, path
}

func write(t testing.TB, path, msg string) {
	t.Helper()
	c, err := net.Dial("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
}

func goroutinesEnd(t *testing.T, before int) {
	t.Helper()
	unixsocktest.Within(t, limit, "the goroutines end", func() {
		for runtime.NumGoroutine() > before+1 { // Within's own
			time.Sleep(time.Millisecond)
		}
	})
}

// A close that waits does not wait for good, however many there are.
func TestFDCloserEndsTheWait(t *testing.T) {
	var c unixsock.FDCloser
	var fds []int
	for range 40 {
		fds = append(fds, unixsocktest.SlowToClose(t))
	}
	before := runtime.NumGoroutine()
	for _, fd := range fds {
		c.CloseFD(fd)
	}
	goroutinesEnd(t, before)
	for _, fd := range fds {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != unix.EBADF {
			t.Errorf("descriptor %d: %v, want it closed", fd, err)
		}
	}
	if c.Busy() {
		t.Error("closes are still counted")
	}
}

// While too many closes wait, a message comes without its descriptors.
func TestReaderWhileBusy(t *testing.T) {
	conn, path := listen(t)
	defer unixsock.CloseWithin(conn, nil, time.Second)
	unixsocktest.Send(t, path, unix.SOCK_DGRAM, "one", unixsocktest.SlowToClose(t), unixsocktest.SlowToClose(t))
	write(t, path, "two")
	rc, _ := conn.SyscallConn()
	before := runtime.NumGoroutine()
	var c unixsock.FDCloser
	c.AddPending(unixsock.MaxPendingCloses)
	r := unixsock.Reader{Closer: &c}
	p, oob := make([]byte, 16), make([]byte, unix.CmsgSpace(253*4))
	recv := func(want string, lost bool) {
		t.Helper()
		unixsocktest.Within(t, limit, want, func() {
			n, oobn, flags, err := r.Recv(rc, p, oob)
			if err != nil || string(p[:n]) != want || oobn != 0 || (flags&unix.MSG_CTRUNC != 0) != lost {
				t.Errorf("%q, %d bytes of control data, flags %#x, %v; want %q", p[:n], oobn, flags, err, want)
			}
		})
	}
	recv("one", true)
	recv("two", false)
	time.AfterFunc(20*time.Millisecond, func() { write(t, path, "three") })
	recv("three", false) // waited for
	c.AddPending(-unixsock.MaxPendingCloses)
	write(t, path, "four")
	recv("four", false)
	r.Release()
	goroutinesEnd(t, before)
}

// A receive that no signal ends is left behind, up to a number.
func TestReaderGoesOnWithoutAHeldReceive(t *testing.T) {
	conn, path := listen(t)
	defer unixsock.CloseWithin(conn, nil, time.Second)
	rc, _ := conn.SyscallConn()
	before := runtime.NumGoroutine()
	hold, held := make(chan struct{}), atomic.Int32{}
	var c unixsock.FDCloser
	c.AddPending(unixsock.MaxPendingCloses)
	r := unixsock.Reader{Closer: &c, Recvmsg: func(fd int, p, oob []byte, flags int) (int, int, int, unix.Sockaddr, error) {
		n, oobn, f, from, err := unix.Recvmsg(fd, p, oob, flags)
		if err == nil && string(p[:n]) == "hold" {
			held.Add(1)
			<-hold
		}
		return n, oobn, f, from, err
	}}
	p := make([]byte, 16)
	write(t, path, "hold")
	write(t, path, "next")
	unixsocktest.Within(t, limit, "the next message", func() {
		if _, _, _, err := r.Recv(rc, p, nil); !errors.Is(err, unixsock.ErrReadHeld) {
			t.Errorf("a held receive: %v, want ErrReadHeld", err)
		}
		if n, _, _, err := r.Recv(rc, p, nil); err != nil || string(p[:n]) != "next" {
			t.Errorf("%q, %v", p[:n], err)
		}
	})
	close(hold)
	r.Release()
	goroutinesEnd(t, before)
	if held.Load() != 1 {
		t.Errorf("%d receives held", held.Load())
	}
}

func TestReaderEnds(t *testing.T) {
	conn, _ := listen(t)
	rc, _ := conn.SyscallConn()
	r := unixsock.Reader{Closer: &unixsock.FDCloser{}}
	_ = conn.SetReadDeadline(time.Unix(1, 0))
	if _, _, _, err := r.Recv(rc, make([]byte, 1), nil); !unixsock.Ended(err) {
		t.Errorf("past the deadline: %v", err)
	}
	conn.Close()
	if _, _, _, err := r.Recv(rc, make([]byte, 1), nil); !unixsock.Ended(err) {
		t.Errorf("closed: %v", err)
	}
}

// Closing a socket closes what is in the messages nobody read.
func TestCloseWithin(t *testing.T) {
	conn, path := listen(t)
	unixsocktest.Send(t, path, unix.SOCK_DGRAM, "unread", unixsocktest.SlowToClose(t))
	if !unixsock.CloseWithin(conn, nil, limit) {
		t.Error("the socket is not closed")
	}
	block := make(chan struct{})
	defer close(block)
	conn, _ = listen(t)
	defer conn.Close()
	if unixsock.CloseWithin(conn, func() { <-block }, time.Millisecond) {
		t.Error("a close that still waits is reported as done")
	}
}

func TestReaderAllocatesNothing(t *testing.T) {
	conn, path := listen(t)
	defer conn.Close()
	rc, _ := conn.SyscallConn()
	c, err := net.Dial("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := unixsock.Reader{Closer: &unixsock.FDCloser{}}
	p, oob, msg := make([]byte, 64), make([]byte, 64), []byte("m")
	// unix.Recvmsg allocates the sender's address.
	base := testing.AllocsPerRun(200, func() {
		c.Write(msg)
		_ = rc.Read(recvOnce)
	})
	if n := testing.AllocsPerRun(200, func() {
		c.Write(msg)
		if _, _, _, err := r.Recv(rc, p, oob); err != nil {
			t.Fatal(err)
		}
	}); n > base {
		t.Errorf("%v allocations a message, %v for the system call alone", n, base)
	}
}

var (
	recvP, recvOOB = make([]byte, 64), make([]byte, 64)
	recvOnce       = func(fd uintptr) bool {
		_, _, _, _, err := unix.Recvmsg(int(fd), recvP, recvOOB, unix.MSG_CMSG_CLOEXEC)
		return err != unix.EAGAIN
	}
)

func BenchmarkReader(b *testing.B) {
	conn, path := listen(b)
	defer conn.Close()
	rc, _ := conn.SyscallConn()
	c, err := net.Dial("unixgram", path)
	if err != nil {
		b.Fatal(err)
	}
	defer c.Close()
	msg, p, oob := []byte("m"), make([]byte, 64), make([]byte, 64)
	b.Run("recvmsg", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			c.Write(msg)
			_ = rc.Read(recvOnce)
		}
	})
	b.Run("Reader", func(b *testing.B) {
		b.ReportAllocs()
		r := unixsock.Reader{Closer: &unixsock.FDCloser{}}
		for b.Loop() {
			c.Write(msg)
			r.Recv(rc, p, oob)
		}
	})
}

// Whether there is room for descriptors is seen when the message comes, not
// when the wait for it begins.
func TestReaderNoLongerBusy(t *testing.T) {
	conn, path := listen(t)
	defer conn.Close()
	rc, _ := conn.SyscallConn()
	var c unixsock.FDCloser
	c.AddPending(unixsock.MaxPendingCloses)
	waits := make(chan struct{}, 1)
	r := unixsock.Reader{Closer: &c, Recvmsg: func(fd int, p, oob []byte, flags int) (int, int, int, unix.Sockaddr, error) {
		n, oobn, f, from, err := unix.Recvmsg(fd, p, oob, flags)
		if err == unix.EAGAIN {
			select {
			case waits <- struct{}{}:
			default:
			}
		}
		return n, oobn, f, from, err
	}}
	defer r.Release()
	go func() {
		<-waits
		c.AddPending(-unixsock.MaxPendingCloses)
		var pipe [2]int
		if err := unix.Pipe2(pipe[:], unix.O_CLOEXEC); err != nil {
			t.Error(err)
		}
		unixsocktest.Send(t, path, unix.SOCK_DGRAM, "FDSTORE=1", pipe[0], pipe[1])
	}()
	p, oob := make([]byte, 16), make([]byte, unix.CmsgSpace(8))
	unixsocktest.Within(t, limit, "the message", func() {
		n, oobn, flags, err := r.Recv(rc, p, oob)
		if err != nil || string(p[:n]) != "FDSTORE=1" || flags&unix.MSG_CTRUNC != 0 {
			t.Errorf("%q, flags %#x, %v", p[:n], flags, err)
		}
		msgs, _ := unix.ParseSocketControlMessage(oob[:oobn])
		if len(msgs) != 1 {
			t.Fatalf("%d control messages, want the descriptors", len(msgs))
		}
		fds, _ := unix.ParseUnixRights(&msgs[0])
		for _, fd := range fds {
			c.CloseFD(fd)
		}
	})
}
