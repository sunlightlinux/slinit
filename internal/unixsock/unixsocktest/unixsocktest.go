// Package unixsocktest makes descriptors for the tests of what receives them
// from other processes.
package unixsocktest

import (
	"net"
	"runtime"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// SlowToClose returns a descriptor that takes long to close, until the end
// of the test at most. The caller owns it.
func SlowToClose(t testing.TB) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback: %v", err)
	}
	defer ln.Close()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	sa := &unix.SockaddrInet4{Port: ln.Addr().(*net.TCPAddr).Port, Addr: [4]byte{127, 0, 0, 1}}
	if err := unix.Connect(fd, sa); err != nil {
		t.Fatal(err)
	}
	peer, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = peer.(*net.TCPConn).SetLinger(0)
		peer.Close()
	})
	_ = peer.(*net.TCPConn).SetReadBuffer(4096)
	if err := unix.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	for data := make([]byte, 1<<16); ; {
		if _, err := unix.Write(fd, data); err != nil {
			break // the buffers are full
		}
	}
	if err := unix.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
	if err := unix.SetsockoptLinger(fd, unix.SOL_SOCKET, unix.SO_LINGER, &unix.Linger{Onoff: 1, Linger: 600}); err != nil {
		t.Fatal(err)
	}
	return fd
}

// Send sends data with the descriptors fds to the socket at path and closes
// them here, so that whoever receives them, or drops them, is the last.
// Nothing may be reading yet.
func Send(t testing.TB, path string, typ int, data string, fds ...int) {
	t.Helper()
	sock, err := unix.Socket(unix.AF_UNIX, typ|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(sock)
	if err := unix.Connect(sock, &unix.SockaddrUnix{Name: path}); err != nil {
		t.Fatal(err)
	}
	err = unix.Sendmsg(sock, []byte(data), unix.UnixRights(fds...), nil, unix.MSG_NOSIGNAL)
	if err != nil {
		drop(t, fds)
	}
	if err == unix.EPERM {
		t.Skip("the socket refuses descriptors")
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		unix.Close(fd)
	}
}

// drop closes fds without a wait.
func drop(t testing.TB, fds []int) {
	for _, fd := range fds {
		_ = unix.SetsockoptLinger(fd, unix.SOL_SOCKET, unix.SO_LINGER, &unix.Linger{Onoff: 1})
		unix.Close(fd)
	}
}

// Within fails the test when f takes longer than d.
func Within(t testing.TB, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		buf := make([]byte, 1<<16)
		t.Fatalf("%s: not after %v\n%s", what, d, buf[:runtime.Stack(buf, true)])
	}
}
