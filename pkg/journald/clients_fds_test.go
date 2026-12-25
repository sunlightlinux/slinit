package journald

import (
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/internal/unixsock/unixsocktest"
)

// sendOn sends data with fds, which are closed here, over conn. Nothing may be
// reading yet: the last close of one of them would be the one here.
func sendOn(t *testing.T, conn net.Conn, data string, fds ...int) {
	t.Helper()
	_, _, err := conn.(*net.UnixConn).WriteMsgUnix([]byte(data), unix.UnixRights(fds...), nil)
	for _, fd := range fds {
		if err != nil {
			_ = unix.SetsockoptLinger(fd, unix.SOL_SOCKET, unix.SO_LINGER, &unix.Linger{Onoff: 1})
		}
		unix.Close(fd)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func acceptsFDs(t *testing.T, conn net.Conn) {
	t.Helper()
	if _, supported := unixsock.RefusesFDs(conn.(*net.UnixConn)); supported {
		t.Skip("the kernel refuses descriptors on this socket")
	}
}

const streamHeader = "id\n\n6\n0\n0\n0\n0\n"

// The native socket does not wait for a descriptor it was sent, taken or
// not, nor does its stop.
func TestNativeDoesNotWaitForDescriptors(t *testing.T) {
	for name, pending := range map[string]int{"taken": 0, "not taken": unixsock.MaxPendingCloses} {
		t.Run(name, func(t *testing.T) {
			path := tmpSocketPath(t)
			sink := &keepSink{}
			r, err := NewNativeReceiver(path, NewClients(sink))
			if err != nil {
				t.Fatal(err)
			}
			r.closer.AddPending(pending)
			unixsocktest.Send(t, path, unix.SOCK_DGRAM, "MESSAGE=with\n", unixsocktest.SlowToClose(t), unixsocktest.SlowToClose(t))
			unixsocktest.Send(t, path, unix.SOCK_DGRAM, "", unixsocktest.SlowToClose(t))
			unixsocktest.Send(t, path, unix.SOCK_DGRAM, "MESSAGE=after\n")
			r.Run(t.Context())
			sink.find(t, "with")
			sink.find(t, "after")
			unixsocktest.Within(t, 20*time.Second, "Stop", func() {
				if err := r.Stop(); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// Stop of a native socket whose messages nobody read.
func TestNativeStopWithUnreadDescriptors(t *testing.T) {
	path := tmpSocketPath(t)
	r, err := NewNativeReceiver(path, NewClients(&keepSink{}))
	if err != nil {
		t.Fatal(err)
	}
	unixsocktest.Send(t, path, unix.SOCK_DGRAM, "MESSAGE=unread\n", unixsocktest.SlowToClose(t))
	unixsocktest.Within(t, 20*time.Second, "Stop", func() { r.Stop() })
}

// Nor does a stream wait, or keep the others waiting.
func TestStreamDoesNotWaitForDescriptors(t *testing.T) {
	for name, pending := range map[string]int{"taken": 0, "not taken": unixsock.MaxPendingCloses} {
		t.Run(name, func(t *testing.T) {
			path := tmpSocketPath(t)
			sink := &keepSink{}
			s, err := NewStreamServer(path, NewClients(sink))
			if err != nil {
				t.Fatal(err)
			}
			s.closer.AddPending(pending)
			conn, other := dialStream(t, path), dialStream(t, path)
			acceptsFDs(t, conn)
			sendOn(t, conn, streamHeader+"with\n", unixsocktest.SlowToClose(t), unixsocktest.SlowToClose(t))
			sendOn(t, conn, "after\n")
			sendOn(t, other, streamHeader+"other\n")
			s.Run()
			sink.find(t, "with")
			sink.find(t, "after")
			sink.find(t, "other")
			unixsocktest.Within(t, 20*time.Second, "Stop", func() {
				if err := s.Stop(); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

// What a client sent and nobody read goes with its connection: one that is
// refused, one that broke the protocol, and one never accepted.
func TestStreamClosesUnreadDescriptors(t *testing.T) {
	path := tmpSocketPath(t)
	sink := &keepSink{}
	s, err := NewStreamServer(path, NewClients(sink))
	if err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Getuid())
	s.perUID[uid] = streamsPerUID - 1
	if uid == 0 {
		t.Skip("root has no limit of its own")
	}
	broke, refused := dialStream(t, path), dialStream(t, path)
	acceptsFDs(t, broke)
	// More than one read takes, so that the last message stays unread.
	sendOn(t, broke, "id\n\nx\n"+strings.Repeat("-", 2*streamReadSize))
	sendOn(t, broke, "more\n", unixsocktest.SlowToClose(t))
	sendOn(t, refused, streamHeader, unixsocktest.SlowToClose(t))
	// Its end, for when it gets the one place and the other is refused.
	if err := refused.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	s.Run()
	unixsocktest.Within(t, 20*time.Second, "a connection after them", func() {
		for { // until the broken one's place is free
			conn := dialStream(t, path)
			conn.Write([]byte(streamHeader + "served\n"))
			sink.mu.Lock()
			n := len(sink.evts)
			sink.mu.Unlock()
			conn.Close()
			if n > 0 {
				return
			}
			time.Sleep(time.Millisecond)
		}
	})
	unixsocktest.Within(t, 20*time.Second, "Stop", func() {
		if err := s.Stop(); err != nil {
			t.Error(err)
		}
	})

	if s, err = NewStreamServer(path, NewClients(sink)); err != nil {
		t.Fatal(err)
	}
	sendOn(t, dialStream(t, path), streamHeader, unixsocktest.SlowToClose(t))
	unixsocktest.Within(t, 20*time.Second, "Stop with one not accepted", func() { s.Stop() })
}
