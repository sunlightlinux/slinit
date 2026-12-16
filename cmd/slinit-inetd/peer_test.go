package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// unixPair returns both ends of a Unix stream connection: the server's,
// as accept returns it to handle, and the client's, bound to bind ("" is
// unbound, a leading NUL the abstract namespace) as a hostile client can
// bind it: net.Dial would not take a name with a NUL in it.
func unixPair(t *testing.T, bind string) (server net.Conn, client *os.File) {
	t.Helper()
	// Not t.TempDir: the test's name makes it too long for sun_path.
	dir, err := os.MkdirTemp("", "i")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ln, err := net.Listen("unix", filepath.Join(dir, "l"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	client = os.NewFile(uintptr(fd), "client")
	t.Cleanup(func() { client.Close() })
	if bind != "" {
		// Not unix.Bind, which refuses a path that fills sun_path.
		sa := unix.RawSockaddrUnix{Family: unix.AF_UNIX}
		for i := range bind {
			sa.Path[i] = int8(bind[i])
		}
		if _, _, errno := unix.Syscall(unix.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&sa)),
			unsafe.Offsetof(sa.Path)+uintptr(len(bind))); errno != 0 {
			t.Fatalf("bind %q: %v", bind, errno)
		}
	}
	if err := unix.Connect(fd, &unix.SockaddrUnix{Name: ln.Addr().String()}); err != nil {
		t.Fatal(err)
	}
	if server, err = ln.Accept(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	return server, client
}

// instanceEnv runs one instance for server and returns the peer
// variables it has, one NAME=value per line.
func instanceEnv(t *testing.T, server net.Conn, mode fdsMode) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "env")
	err := handle(server, handler{
		argv: []string{"/bin/sh", "-c", `env | grep -E '^(REMOTE_|SO_COOKIE)' | sort > "$0"`, out},
		mode: mode, fdname: defaultFDName, quiet: true})
	if err != nil {
		t.Fatalf("handle: %v", err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// cookieOf is conn's SO_COOKIE line, or fails.
func cookieOf(t *testing.T, conn net.Conn) string {
	t.Helper()
	f, err := connFile(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := unix.GetsockoptUint64(int(f.Fd()), unix.SOL_SOCKET, unix.SO_COOKIE)
	if err != nil {
		t.Skipf("no SO_COOKIE here: %v", err)
	}
	return "SO_COOKIE=" + strconv.FormatUint(c, 10)
}

// systemd tells an Accept=yes instance who connected in REMOTE_ADDR and
// REMOTE_PORT, and gives it the connection's SO_COOKIE; a slinit-inetd
// instance had none of them. Both ways to hand the connection over, an
// IPv6 peer, and an IPv4 one of an IPv6 listener, written as IPv4.
func TestInstanceIPPeerEnv(t *testing.T) {
	withSelf(t, procSelfExe, buildHelper(t))
	procSelfExe = selfPath // this test binary is not the helper
	// The helper's own values are about another connection.
	t.Setenv("REMOTE_ADDR", "10.9.8.7")
	t.Setenv("REMOTE_PORT", "1")
	t.Setenv("SO_COOKIE", "0")
	for _, c := range []struct{ name, listen, dial, want string }{
		{"ipv4", "127.0.0.1:0", "127.0.0.1", "127.0.0.1"},
		{"ipv6", "[::1]:0", "::1", "::1"},
		{"mapped", "[::]:0", "127.0.0.1", "127.0.0.1"},
	} {
		for _, mode := range []fdsMode{fdsStdio, fdsListen} {
			t.Run(c.name+"/"+string(mode), func(t *testing.T) {
				ln, err := net.Listen("tcp", c.listen)
				if err != nil {
					t.Skipf("listen %s: %v", c.listen, err)
				}
				defer ln.Close()
				peer, err := net.Dial("tcp", net.JoinHostPort(c.dial, strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)))
				if err != nil {
					t.Skipf("dial: %v", err)
				}
				defer peer.Close()
				server, err := ln.Accept()
				if err != nil {
					t.Fatal(err)
				}
				defer server.Close()
				want := fmt.Sprintf("REMOTE_ADDR=%s\nREMOTE_PORT=%d\n%s",
					c.want, peer.LocalAddr().(*net.TCPAddr).Port, cookieOf(t, server))
				if got := instanceEnv(t, server, mode); got != want {
					t.Errorf("the instance has\n%s\nwant\n%s", got, want)
				}
			})
		}
	}
}

// addrConn is a connection whose peer is addr.
type addrConn struct {
	net.Conn
	addr net.Addr
}

func (c addrConn) RemoteAddr() net.Addr { return c.addr }

// A link-local address means nothing without its interface.
func TestPeerEnvZone(t *testing.T) {
	env := peerEnv(addrConn{addr: &net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 70, Zone: "eth0"}}, -1)
	if got, want := strings.Join(env, " "), "REMOTE_ADDR=fe80::1%eth0 REMOTE_PORT=70"; got != want {
		t.Errorf("peerEnv = %q; want %q", got, want)
	}
}

// A Unix client names itself, with any bytes: what the instance gets is
// escaped as systemd escapes it, is cut short at no NUL, and has no
// REMOTE_PORT. An unbound client has no REMOTE_ADDR, not the helper's.
func TestInstanceUnixPeerEnv(t *testing.T) {
	t.Setenv("REMOTE_ADDR", "10.9.8.7")
	t.Setenv("REMOTE_PORT", "1")
	dir, err := os.MkdirTemp("", "p")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	uniq := fmt.Sprintf("slinit-%d", os.Getpid())
	full := dir + "/" + strings.Repeat("x", 108-len(dir)-1) // no room for a NUL
	for _, c := range []struct{ name, bind, want string }{
		{"unnamed", "", ""},
		{"path", dir + "/c", dir + "/c"},
		{"path with a newline", dir + "/a\nREMOTE_PORT=22", dir + `/a\nREMOTE_PORT=22`},
		{"path that fills sun_path", full, full},
		{"abstract", "\x00" + uniq, "@" + uniq},
		{"abstract with a NUL", "\x00" + uniq + "\x00x\xff\"", "@" + uniq + `\000x\377\"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			server, _ := unixPair(t, c.bind)
			want := cookieOf(t, server)
			if c.want != "" {
				want = "REMOTE_ADDR=" + c.want + "\n" + want
			}
			if got := instanceEnv(t, server, fdsStdio); got != want {
				t.Errorf("the instance has\n%s\nwant\n%s", got, want)
			}
		})
	}
}

// A relative path, which the kernel hands back as it was bound, must not
// pass for an abstract name by beginning with '@'.
func TestUnixPeer(t *testing.T) {
	for in, want := range map[string]string{
		"":           "",
		"\x00":       "",
		"@web\x00":   "",
		"web\x00":    "",
		"\x00web":    "@web",
		"/a b\x00":   "/a b",
		"/a\t\\\x7f": `/a\t\\\177`,
	} {
		if got := unixPeer([]byte(in)); got != want {
			t.Errorf("unixPeer(%q) = %q; want %q", in, got, want)
		}
	}
}

// The log line naming the client wrote its address raw, so a newline in
// a path it had bound began a line of its choosing in the service's log.
func TestLoggedUnixPeerIsEscaped(t *testing.T) {
	dir, err := os.MkdirTemp("", "p")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	server, _ := unixPair(t, dir+"/a\nforged")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := os.Stderr
	os.Stderr = w
	err = handle(server, handler{argv: []string{"/bin/true"}, mode: fdsStdio})
	os.Stderr = old
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	r.SetReadDeadline(time.Now().Add(10 * time.Second))
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(out); strings.Count(got, "\n") != 1 || !strings.Contains(got, dir+`/a\nforged on `) {
		t.Errorf("logged %q; want one line with the newline escaped", got)
	}
}
