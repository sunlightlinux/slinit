package service

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// The TCP and IP options are read back from the kernel on the listeners
// they apply to, and what does not apply to the Unix socket is no error.
func TestInetSocketOptionsApplied(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	o := SocketOptions{
		FreeBind: true, Broadcast: true, NoDelay: true,
		KeepAliveTime: 77, KeepAliveInterval: 8, KeepAliveProbes: 3, DeferAccept: 5,
		IPTOS: 0x10 + 1, IPTTL: 42 + 1, TCPCongestion: "reno",
	}
	s, log := openWithOpts(t, o, sock, "tcp4:127.0.0.1:0", "tcp6:[::1]:0", "udp4:127.0.0.1:0")
	fds := s.listenFDs()
	for _, c := range []struct {
		name                 string
		listener, level, opt int
		want                 int
	}{
		{"tcp4 IP_FREEBIND", 1, unix.IPPROTO_IP, unix.IP_FREEBIND, 1},
		{"tcp6 IPV6_FREEBIND", 2, unix.IPPROTO_IPV6, unix.IPV6_FREEBIND, 1},
		{"udp4 IP_FREEBIND", 3, unix.IPPROTO_IP, unix.IP_FREEBIND, 1},
		{"tcp4 TCP_NODELAY", 1, unix.SOL_TCP, unix.TCP_NODELAY, 1},
		{"tcp6 TCP_NODELAY", 2, unix.SOL_TCP, unix.TCP_NODELAY, 1},
		{"udp4 SO_BROADCAST", 3, unix.SOL_SOCKET, unix.SO_BROADCAST, 1},
		{"tcp4 TCP_KEEPIDLE", 1, unix.SOL_TCP, unix.TCP_KEEPIDLE, 77},
		{"tcp4 TCP_KEEPINTVL", 1, unix.SOL_TCP, unix.TCP_KEEPINTVL, 8},
		{"tcp4 TCP_KEEPCNT", 1, unix.SOL_TCP, unix.TCP_KEEPCNT, 3},
		{"tcp4 IP_TOS", 1, unix.IPPROTO_IP, unix.IP_TOS, 0x10},
		{"tcp4 IP_TTL", 1, unix.IPPROTO_IP, unix.IP_TTL, 42},
		{"tcp6 IPV6_UNICAST_HOPS", 2, unix.IPPROTO_IPV6, unix.IPV6_UNICAST_HOPS, 42},
	} {
		if v := getInt(t, fds[c.listener], c.level, c.opt); v != c.want {
			t.Errorf("%s is %d, want %d", c.name, v, c.want)
		}
	}
	// The kernel rounds it up to a number of retransmissions.
	if v := getInt(t, fds[1], unix.SOL_TCP, unix.TCP_DEFER_ACCEPT); v < 5 {
		t.Errorf("tcp4 TCP_DEFER_ACCEPT is %d, want at least 5", v)
	}
	if v, err := unix.GetsockoptString(fds[1], unix.SOL_TCP, unix.TCP_CONGESTION); err != nil || strings.TrimRight(v, "\x00") != "reno" {
		t.Errorf("tcp4 TCP_CONGESTION is %q (%v), want reno", v, err)
	}
	if errs, _ := log.logged(); errs != "" {
		t.Errorf("errors logged: %s", errs)
	}

	// Without them the kernel's defaults stand.
	s, _ = openWithOpts(t, SocketOptions{}, "tcp4:127.0.0.1:0")
	fd := s.listenFDs()[0]
	if getInt(t, fd, unix.IPPROTO_IP, unix.IP_FREEBIND) != 0 || getInt(t, fd, unix.SOL_TCP, unix.TCP_NODELAY) != 0 {
		t.Error("an option nobody asked for is on")
	}
}

// socket-free-bind opens a listener on an address the machine does not
// have (yet), which fails without it.
func TestSocketFreeBindAddressNotThere(t *testing.T) {
	const absent = "tcp4:192.0.2.77:0" // TEST-NET-1
	s := NewProcessService(NewServiceSet(&fmtLogger{}), "nofree")
	s.Record().SetSocketDetails(absent, 0, -1, -1)
	s.Record().SetSocketPaths([]string{absent})
	if err := s.openSocket(); err == nil {
		s.closeSocket()
		t.Skip("this machine binds to any address (ip_nonlocal_bind, or it has 192.0.2.77)")
	}
	openWithOpts(t, SocketOptions{FreeBind: true}, absent)
}

// socket-bind-to-device restricts the listener to the interface, and keeps
// it closed when there is no such interface: open, it would be on all.
func TestSocketBindToDevice(t *testing.T) {
	const listen = "tcp4:127.0.0.1:0"
	s, _ := openWithOpts(t, SocketOptions{BindToDevice: "lo"}, listen, "udp4:127.0.0.1:0")
	for i, fd := range s.listenFDs() {
		if v, err := unix.GetsockoptString(fd, unix.SOL_SOCKET, unix.SO_BINDTODEVICE); err != nil || strings.TrimRight(v, "\x00") != "lo" {
			t.Errorf("listener %d: SO_BINDTODEVICE is %q (%v), want lo", i, v, err)
		}
	}
	bad := NewProcessService(NewServiceSet(&fmtLogger{}), "nodev")
	bad.Record().SetSocketDetails(listen, 0, -1, -1)
	bad.Record().SetSocketPaths([]string{listen})
	bad.Record().SetSocketOptions(SocketOptions{BindToDevice: "nosuchif0"})
	err := bad.openSocket()
	if err == nil {
		bad.closeSocket()
		t.Fatal("the socket was opened without its interface")
	}
	if !strings.Contains(err.Error(), "socket-bind-to-device nosuchif0") {
		t.Errorf("error %q does not name the interface", err)
	}
}

// What needs a privilege or a new kernel is set where it can be, and a
// refusal is noted, not an error.
func TestSocketOptionsThatMayBeRefused(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s.sock")
	o := SocketOptions{Transparent: true, Mark: 7 + 1, PassPIDFD: true, RefuseFDs: true}
	s, log := openWithOpts(t, o, "tcp4:127.0.0.1:0", sock)
	fds := s.listenFDs()
	errs, infos := log.logged()
	if errs != "" {
		t.Errorf("errors logged: %s", errs)
	}
	for _, c := range []struct {
		name                       string
		listener, level, opt, want int
	}{
		{"IP_TRANSPARENT/IPV6_TRANSPARENT", 0, unix.IPPROTO_IP, unix.IP_TRANSPARENT, 1},
		{"SO_MARK", 0, unix.SOL_SOCKET, unix.SO_MARK, 7},
		{"SO_PASSPIDFD", 1, unix.SOL_SOCKET, unix.SO_PASSPIDFD, 1},
		{"SO_PASSRIGHTS", 1, unix.SOL_SOCKET, unix.SO_PASSRIGHTS, 0},
	} {
		path := s.Record().socketPaths[c.listener]
		if strings.Contains(infos, path+": failed to set "+c.name+" socket option") {
			continue
		}
		if v := getInt(t, fds[c.listener], c.level, c.opt); v != c.want {
			t.Errorf("%s is %d and no refusal is logged, want %d", c.name, v, c.want)
		}
	}
}

func TestSocketPipeSize(t *testing.T) {
	size := func(o SocketOptions) int {
		s, log := openWithOpts(t, o, "fifo:"+filepath.Join(t.TempDir(), "p"))
		v, err := unix.FcntlInt(uintptr(s.listenFDs()[0]), unix.F_GETPIPE_SZ, 0)
		if errs, _ := log.logged(); err != nil || errs != "" {
			t.Fatalf("F_GETPIPE_SZ: %v; logged %q", err, errs)
		}
		return v
	}
	if def := size(SocketOptions{}); def == 256<<10 {
		t.Skip("256K is this kernel's default")
	}
	if v := size(SocketOptions{PipeSize: 256 << 10}); v != 256<<10 {
		t.Errorf("the pipe holds %d bytes, want %d", v, 256<<10)
	}
}
