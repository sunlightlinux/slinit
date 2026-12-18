package unixsock

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// supported reports whether the kernel has SO_PASSRIGHTS, asked of a
// socket of its own.
func supported(t *testing.T) bool {
	t.Helper()
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	_, err = unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PASSRIGHTS)
	return err == nil
}

// A descriptor sent to the socket is refused, data alone is not; a
// connection accepted from a listener behaves as the listener does. On a
// kernel without SO_PASSRIGHTS the socket still works as before.
func TestRefuseFDs(t *testing.T) {
	want := error(nil)
	if supported(t) {
		want = unix.EPERM
	}
	// Straight to the system call: WriteMsgUnix refuses a connected
	// datagram socket.
	sendmsg := func(c *net.UnixConn, oob []byte) (err error) {
		rc, rerr := c.SyscallConn()
		if rerr != nil {
			return rerr
		}
		if cerr := rc.Control(func(fd uintptr) {
			err = unix.Sendmsg(int(fd), []byte("x"), oob, nil, unix.MSG_NOSIGNAL)
		}); cerr != nil {
			return cerr
		}
		return err
	}
	send := func(c *net.UnixConn) {
		t.Helper()
		if err := sendmsg(c, nil); err != nil {
			t.Errorf("data alone: %v", err)
		}
		if err := sendmsg(c, unix.UnixRights(int(os.Stdin.Fd()))); !errors.Is(err, want) {
			t.Errorf("a descriptor: %v, want %v", err, want)
		}
	}

	gram := &net.UnixAddr{Name: filepath.Join(t.TempDir(), "g"), Net: "unixgram"}
	g, err := net.ListenUnixgram("unixgram", gram)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	RefuseFDs(g)
	c, err := net.DialUnix("unixgram", nil, gram)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	send(c)

	stream := &net.UnixAddr{Name: filepath.Join(t.TempDir(), "s"), Net: "unix"}
	l, err := net.ListenUnix("unix", stream)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	RefuseFDs(l)
	if c, err = net.DialUnix("unix", nil, stream); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	send(c)
	if want == nil {
		t.Skip("no SO_PASSRIGHTS in this kernel: only checked that nothing else changes")
	}
}
