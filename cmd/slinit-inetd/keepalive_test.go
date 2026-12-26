package main

import (
	"net"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A connection keeps the keepalive slinit gave the listener. Go's Accept
// wrote its own 15 seconds over it, so socket-keepalive's documented two
// hours never held under socket-accept, nor would the settings of the time.
func TestConnectionKeepsTheListenersKeepAlive(t *testing.T) {
	for _, on := range []bool{true, false} {
		base, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Skipf("no loopback tcp: %v", err)
		}
		defer base.Close()
		f, err := base.(*net.TCPListener).File()
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		fd := int(f.Fd())
		if on {
			for _, o := range [][3]int{{unix.SOL_SOCKET, unix.SO_KEEPALIVE, 1}, {unix.SOL_TCP, unix.TCP_KEEPIDLE, 77},
				{unix.SOL_TCP, unix.TCP_KEEPINTVL, 8}, {unix.SOL_TCP, unix.TCP_KEEPCNT, 3}} {
				if err := unix.SetsockoptInt(fd, o[0], o[1], o[2]); err != nil {
					t.Fatal(err)
				}
			}
		}
		config := keepAliveOf(fd)
		want := net.KeepAliveConfig{}
		if on {
			want = net.KeepAliveConfig{Enable: true, Idle: 77 * time.Second, Interval: 8 * time.Second, Count: 3}
		}
		if config != want {
			t.Fatalf("keepalive %v: read %+v from the listener, want %+v", on, config, want)
		}
		if !on {
			continue
		}
		peer, err := net.Dial("tcp", base.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer peer.Close()
		conn, err := keepAliveListener{base, config}.Accept()
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		cf, err := conn.(*net.TCPConn).File()
		if err != nil {
			t.Fatal(err)
		}
		defer cf.Close()
		if got := keepAliveOf(int(cf.Fd())); got != want {
			t.Errorf("the connection has %+v, want %+v", got, want)
		}
	}
	// A Unix listener has none, whatever SO_KEEPALIVE says.
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[0])
	defer unix.Close(pair[1])
	if err := unix.SetsockoptInt(pair[0], unix.SOL_SOCKET, unix.SO_KEEPALIVE, 1); err != nil {
		t.Fatal(err)
	}
	if c := keepAliveOf(pair[0]); c.Enable {
		t.Errorf("a Unix socket has the TCP keepalive %+v", c)
	}
}

// An MPTCP listener, which Go makes where the kernel has it, was taken for
// no TCP one, and its connections had Go's 15 seconds.
func TestConnectionKeepsTheKeepAliveOfAnMPTCPListener(t *testing.T) {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, unix.IPPROTO_MPTCP)
	if err != nil {
		t.Skipf("no MPTCP here: %v", err)
	}
	f := os.NewFile(uintptr(fd), "mptcp")
	defer f.Close()
	if err := unix.Bind(fd, &unix.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Skipf("no loopback: %v", err)
	}
	if err := unix.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}
	if err := unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_KEEPALIVE, 1); err != nil {
		t.Fatal(err)
	}
	timed := unix.SetsockoptInt(fd, unix.SOL_TCP, unix.TCP_KEEPIDLE, 77) == nil
	config := keepAliveOf(fd)
	if !config.Enable || timed && config.Idle != 77*time.Second {
		t.Fatalf("read %+v from the listener (times settable: %v)", config, timed)
	}
	base, err := net.FileListener(f)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	peer, err := net.Dial("tcp", base.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	conn, err := keepAliveListener{base, config}.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	cf, err := conn.(*net.TCPConn).File()
	if err != nil {
		t.Fatal(err)
	}
	defer cf.Close()
	if v, err := unix.GetsockoptInt(int(cf.Fd()), unix.SOL_TCP, unix.TCP_KEEPIDLE); err == nil && v == 15 {
		t.Errorf("the connection has Go's keepalive time, %d s; the listener's is %v", v, config.Idle)
	}
}
