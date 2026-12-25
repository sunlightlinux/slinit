package unixsock

import (
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// takeSocketCloses leaves no thread for the close of a socket until the
// function it returns is called.
func takeSocketCloses(t *testing.T) (release func()) {
	hold := make(chan struct{})
	for range socketCloses.max {
		socketCloses.run(func() { <-hold })
	}
	release = sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	return release
}

func acceptedConn(t *testing.T) net.Conn {
	t.Helper()
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

// A connection's place is given back when it is closed, not when CloseConn
// has waited long enough.
func TestCloseConnFuncEnds(t *testing.T) {
	release := takeSocketCloses(t)
	var ended atomic.Bool
	CloseConnFunc(acceptedConn(t), func() { ended.Store(true) })
	if ended.Load() {
		t.Error("ended before the close")
	}
	release()
	eventually(t, "ended", ended.Load)
}

func TestRefuserLimit(t *testing.T) {
	release := takeSocketCloses(t)
	var r Refuser
	for range maxRefused {
		r.Close(acceptedConn(t), nil)
	}
	conn, done := acceptedConn(t), make(chan struct{})
	go func() { defer close(done); r.Close(conn, nil) }()
	select {
	case <-done:
		t.Error("one more than the limit is not waited for")
	case <-time.After(50 * time.Millisecond):
	}
	stop := make(chan struct{})
	close(stop)
	r.Close(acceptedConn(t), stop) // does not wait
	release()
	<-done
	eventually(t, "all are closed", socketCloses.idle)
}
