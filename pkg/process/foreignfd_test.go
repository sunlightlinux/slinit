package process

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// closeAllHandler is a service that stores nothing: what comes with a
// message is closed, as the service side does.
type closeAllHandler struct {
	l    *NotifySocketListener
	msgs chan NotifyMessage
}

func (h closeAllHandler) OnNotify(m NotifyMessage, fds []*os.File) {
	for _, f := range fds {
		h.l.closer.Close(f)
	}
	h.msgs <- m
}

// testNotifyListener is a listener on a short path (sun_path is 108
// bytes, and TMPDIR may be long).
func testNotifyListener(t *testing.T) *NotifySocketListener {
	t.Helper()
	dir, err := os.MkdirTemp("", "n")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	old := notifySocketRoot
	SetNotifySocketRoot(dir)
	t.Cleanup(func() { SetNotifySocketRoot(old) })
	l, err := NewNotifySocketListener("s", uint32(os.Getuid()), uint32(os.Getgid()))
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func sendNotify(t *testing.T, path, body string, fds ...int) {
	t.Helper()
	cl, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(cl)
	var oob []byte
	if len(fds) > 0 {
		oob = unix.UnixRights(fds...)
	}
	if err := unix.Sendmsg(cl, []byte(body), oob, &unix.SockaddrUnix{Name: path}, 0); err != nil {
		t.Fatal(err)
	}
}

// lingeringSocket is a TCP socket whose last close waits an hour for a
// peer that does not read: data it cannot deliver, and SO_LINGER.
func lingeringSocket(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Connect(fd, &unix.SockaddrInet4{Port: ln.Addr().(*net.TCPAddr).Port, Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	peer, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// Its close resets the connection, which ends any wait still going on.
	t.Cleanup(func() {
		peer.(*net.TCPConn).SetLinger(0)
		peer.Close()
	})
	buf := make([]byte, 64<<10)
	for {
		if _, err := unix.SendmsgN(fd, buf, nil, nil, unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL); err != nil {
			if err != syscall.EAGAIN {
				t.Fatal(err)
			}
			break
		}
	}
	if err := unix.SetsockoptLinger(fd, unix.SOL_SOCKET, unix.SO_LINGER, &unix.Linger{Onoff: 1, Linger: 3600}); err != nil {
		t.Fatal(err)
	}
	return fd
}

func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: still waiting after 20s", what)
	}
}

// The socket takes messages, and descriptors with them, from any local
// process. The last close of one can wait for as long as its sender
// chose, and it was made by the reader: no later READY=1 or WATCHDOG=1
// was read, and the service's stop, which waits for the reader with the
// service set locked, stopped all of slinit.
func TestNotifyDescriptorWhoseCloseWaits(t *testing.T) {
	l := testNotifyListener(t)
	h := closeAllHandler{l, make(chan NotifyMessage, 4)}
	fd := lingeringSocket(t)
	sendNotify(t, l.Path(), "STATUS=x", fd)
	unix.Close(fd) // before Start: slinit's is the last
	l.Start(h)
	sendNotify(t, l.Path(), "READY=1")
	for ready := false; !ready; {
		select {
		case m := <-h.msgs:
			ready = m.Ready
		case <-time.After(20 * time.Second):
			t.Fatal("READY=1 is not read: the reader waits in a close")
		}
	}
	within(t, "Stop", l.Stop)
}

// The same descriptor in a message nobody has read: closing the socket
// closes it, and Stop waited for that.
func TestNotifyStopWithSuchADescriptorQueued(t *testing.T) {
	l := testNotifyListener(t)
	fd := lingeringSocket(t)
	sendNotify(t, l.Path(), "STATUS=x", fd)
	unix.Close(fd)
	l.Start(nil)
	within(t, "Stop", l.Stop)
}

func TestFDStoreCloseDoesNotWait(t *testing.T) {
	s := NewFDStore(4)
	for _, n := range []string{"a", "b"} {
		if err := s.Add(FDStoreEntry{Name: n, File: os.NewFile(uintptr(lingeringSocket(t)), n)}); err != nil {
			t.Fatal(err)
		}
	}
	within(t, "Remove", func() { s.Remove(func(n string) bool { return n == "a" }) })
	within(t, "Close", s.Close)
}

// A descriptor in non-blocking mode was registered with the Go runtime's
// epoll instance: the runtime woke up for every event on a socket the
// service was using, and registering a file of a FUSE file system asks
// the program behind it, and waits for the answer.
func TestNotifyDescriptorIsNotPolled(t *testing.T) {
	l := testNotifyListener(t)
	got := fdCapture{ch: make(chan []*os.File, 1)}
	l.Start(got)
	defer l.Stop()
	sp, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(sp[0])
	defer unix.Close(sp[1])
	sendNotify(t, l.Path(), "FDSTORE=1", sp[0])
	var fds []*os.File
	select {
	case fds = <-got.ch:
	case <-time.After(20 * time.Second):
		t.Fatal("no message")
	}
	if len(fds) != 1 {
		t.Fatalf("%d descriptors, want 1", len(fds))
	}
	defer fds[0].Close()
	fd := int(fds[0].Fd())
	var a, b unix.Stat_t
	if unix.Fstat(fd, &a) != nil || unix.Fstat(sp[0], &b) != nil || a.Ino != b.Ino {
		t.Fatal("not the socket that was sent")
	}
	if fl, err := unix.FcntlInt(uintptr(sp[0]), unix.F_GETFL, 0); err != nil || fl&unix.O_NONBLOCK == 0 {
		t.Errorf("the sender's O_NONBLOCK was cleared (flags %#x, %v)", fl, err)
	}
	infos, _ := filepath.Glob("/proc/self/fdinfo/*")
	for _, p := range infos {
		b, _ := os.ReadFile(p)
		for _, line := range strings.Split(string(b), "\n") {
			var tfd int
			if _, err := fmt.Sscanf(line, "tfd: %d", &tfd); err == nil && tfd == fd {
				t.Errorf("descriptor %d is registered with the epoll instance %s", fd, p)
			}
		}
	}
}

// A message may carry 253 descriptors, the kernel's limit; all but the
// first 32 were lost, and the sender's pidfd with them.
func TestNotifyManyDescriptors(t *testing.T) {
	l := testNotifyListener(t)
	got := fdCapture{ch: make(chan []*os.File, 1)}
	l.Start(got)
	defer l.Stop()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	send := make([]int, 253)
	for i := range send {
		send[i] = int(r.Fd())
	}
	sendNotify(t, l.Path(), "FDSTORE=1", send...)
	select {
	case fds := <-got.ch:
		for _, f := range fds {
			f.Close()
		}
		if len(fds) != len(send) {
			t.Errorf("%d descriptors arrived, want %d", len(fds), len(send))
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no message")
	}
}
