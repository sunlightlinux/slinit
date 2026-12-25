package unixsock

import (
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// StreamReader returns what to read a connection with that has no use for
// descriptors, and whose peer may send some: c closes them. It is conn
// itself where the kernel refuses them (RefuseFDs on the listener), and for
// a connection that is no unix socket's. For one goroutine.
func StreamReader(conn net.Conn, c *FDCloser) io.Reader {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return conn
	}
	if refuses, _ := RefusesFDs(uc); refuses {
		return conn
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return conn
	}
	return &streamReader{raw: raw, r: Reader{Closer: c}, oob: make([]byte, unix.CmsgSpace(253*4))}
}

type streamReader struct {
	raw syscall.RawConn
	r   Reader
	oob []byte // SCM_MAX_FD descriptors
}

func (s *streamReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, oobn, _, err := s.r.Recv(s.raw, p, s.oob)
	s.r.Release()
	if err != nil {
		return 0, err
	}
	if msgs, err := unix.ParseSocketControlMessage(s.oob[:oobn]); err == nil {
		for i := range msgs {
			fds, _ := unix.ParseUnixRights(&msgs[i])
			for _, fd := range fds {
				s.r.Closer.CloseFD(fd)
			}
		}
	}
	if n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// closeWait is how long CloseConn waits: the usual close is done at once.
const closeWait = time.Second

// CloseConn closes a connection nobody reads any more, or a socket, without
// waiting long for what nobody read (CloseWithin).
func CloseConn(c io.Closer) { CloseConnFunc(c, func() {}) }

// CloseConnFunc is CloseConn, and calls ended once c is closed: that can be
// after it has returned, on another goroutine.
func CloseConnFunc(c io.Closer, ended func()) {
	if !holdsMessages(c) {
		c.Close()
		ended()
		return
	}
	done := make(chan struct{})
	closeApart(c, nil, func() {
		ended()
		close(done)
	})
	t := time.NewTimer(closeWait)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
}

// holdsMessages reports whether descriptors others sent may go with c.
func holdsMessages(c io.Closer) bool {
	switch s := c.(type) {
	case *net.UnixConn:
		refuses, _ := RefusesFDs(s)
		return !refuses
	case *net.UnixListener:
		return true
	case *os.File:
		domain, err := unix.GetsockoptInt(int(s.Fd()), unix.SOL_SOCKET, unix.SO_DOMAIN)
		return err == nil && domain == unix.AF_UNIX
	}
	return false
}

// maxRefused is how many connections one Refuser closes at a time.
const maxRefused = 16

// Refuser closes, in the background, the connections an accept loop does not
// take. The zero value is ready to use.
type Refuser struct {
	once  sync.Once
	slots chan struct{}
}

// Close closes c. It waits while maxRefused others are not closed yet, and
// for as long as stop is open.
func (r *Refuser) Close(c net.Conn, stop <-chan struct{}) {
	if !holdsMessages(c) {
		c.Close()
		return
	}
	r.once.Do(func() { r.slots = make(chan struct{}, maxRefused) })
	select {
	case r.slots <- struct{}{}:
		closeApart(c, nil, func() { <-r.slots })
	case <-stop:
		closeApart(c, nil, func() {})
	}
}
