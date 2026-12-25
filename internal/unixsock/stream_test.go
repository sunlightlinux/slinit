package unixsock_test

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

// A connection is read to its end whatever its peer attached, with room for
// closes and without.
func TestStreamReader(t *testing.T) {
	for _, pending := range []int{0, unixsock.MaxPendingCloses} {
		path := filepath.Join(t.TempDir(), "s")
		l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		unixsocktest.Send(t, path, unix.SOCK_STREAM, "hello", unixsocktest.SlowToClose(t), unixsocktest.SlowToClose(t))
		conn, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		var c unixsock.FDCloser
		c.AddPending(pending)
		unixsocktest.Within(t, limit, "the stream's end", func() {
			if b, err := io.ReadAll(unixsock.StreamReader(conn, &c)); err != nil || string(b) != "hello" {
				t.Errorf("%q, %v", b, err)
			}
			for c.Pending() != pending {
				time.Sleep(time.Millisecond)
			}
			unixsock.CloseConn(conn)
		})
	}
}

func TestStreamReaderDeadline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	r := unixsock.StreamReader(conn, &unixsock.FDCloser{})
	time.AfterFunc(10*time.Millisecond, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	unixsocktest.Within(t, limit, "Read", func() {
		if _, err := r.Read(make([]byte, 1)); !os.IsTimeout(err) {
			t.Errorf("%v, want a timeout", err)
		}
	})
}

// A listener goes with the connections nobody accepted, and an *os.File of
// one as well.
func TestCloseConnUnread(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	f, err := l.File()
	if err != nil {
		t.Fatal(err)
	}
	l.SetUnlinkOnClose(false)
	l.Close()
	unixsocktest.Send(t, path, unix.SOCK_STREAM, "x", unixsocktest.SlowToClose(t))
	unixsocktest.Within(t, limit, "CloseConn", func() { unixsock.CloseConn(f) })
	if _, err := net.Dial("unix", path); err == nil {
		t.Error("the socket is still open")
	}
}
