package main

import (
	"fmt"
	"net"
	"strconv"
	"strings"
	"unsafe"

	"golang.org/x/sys/unix"
)

// peerEnvNames are the variables peerEnv sets. childEnv removes them
// from the helper's own environment first: a value left there from
// elsewhere would be taken for this connection's peer.
var peerEnvNames = []string{"REMOTE_ADDR=", "REMOTE_PORT=", "SO_COOKIE="}

// peerEnv is what systemd tells an Accept=yes instance about its
// connection (service_spawn_internal in src/core/service.c): REMOTE_ADDR
// and REMOTE_PORT for an IP peer, REMOTE_ADDR alone for a Unix peer that
// has an address, and the connection's SO_COOKIE.
//
// An IP address and a port come from the kernel as numbers, so a remote
// host cannot put anything else in them. A Unix peer picks its address
// freely, any bytes but that a path ends at the first NUL: see unixPeer.
// What cannot be read is left out, as systemd does.
func peerEnv(conn net.Conn, fd int) []string {
	var env []string
	switch a := conn.RemoteAddr().(type) {
	case *net.TCPAddr:
		// An IPv4 peer of an IPv6 listener (::ffff:192.0.2.1) is
		// written as IPv4, and a link-local one with its interface
		// (fe80::1%eth0), as systemd writes them.
		addr := a.IP.String()
		if a.Zone != "" && a.IP.To4() == nil {
			addr += "%" + a.Zone
		}
		env = append(env, "REMOTE_ADDR="+addr, "REMOTE_PORT="+strconv.Itoa(a.Port))
	case *net.UnixAddr:
		if addr := unixPeer(rawPeerName(fd)); addr != "" {
			env = append(env, "REMOTE_ADDR="+addr)
		}
	}
	if cookie, err := unix.GetsockoptUint64(fd, unix.SOL_SOCKET, unix.SO_COOKIE); err == nil {
		env = append(env, "SO_COOKIE="+strconv.FormatUint(cookie, 10))
	}
	return env
}

// rawPeerName is the sun_path of fd's peer, as long as the kernel says
// it is; nil when there is none. Go's own net.UnixAddr will not do: it
// ends an abstract name at its first NUL, so "\0web\0x" would pass for
// "\0web", and it writes the leading NUL as '@', which a relative path
// may begin with too.
func rawPeerName(fd int) []byte {
	var sa unix.RawSockaddrUnix
	// One byte more than the structure: for a path that fills sun_path
	// the kernel counts the NUL it adds after it.
	var buf [unsafe.Sizeof(sa) + 1]byte
	n := uint32(len(buf))
	if _, _, errno := unix.Syscall(unix.SYS_GETPEERNAME, uintptr(fd),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); errno != 0 {
		return nil
	}
	if off := uint32(unsafe.Offsetof(sa.Path)); n > off && int(n) <= len(buf) {
		return buf[off:n]
	}
	return nil
}

// unixPeer is REMOTE_ADDR for a Unix peer bound to name: its absolute
// path, or '@' and its abstract name. It is "" for an unbound peer and
// for one bound to a relative path, which says nothing outside the
// peer's own directory. systemd leaves that out too, except that it
// lets a relative path beginning with '@' through, where it looks like
// the abstract name.
func unixPeer(name []byte) string {
	switch {
	case len(name) > 1 && name[0] == 0:
		return "@" + cescape(string(name[1:]))
	case len(name) > 0 && name[0] == '/':
		return cescape(strings.TrimSuffix(string(name), "\x00"))
	}
	return ""
}

// cescape is systemd's cescape(): C escapes for control characters,
// quotes and the backslash, and octal for the rest outside printable
// ASCII. The result has no newline and no NUL.
func cescape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if j := strings.IndexByte("\a\b\f\n\r\t\v\\\"'", c); j >= 0 {
			b.WriteByte('\\')
			b.WriteByte(`abfnrtv\"'`[j])
		} else if c < ' ' || c >= 127 {
			fmt.Fprintf(&b, "\\%03o", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}
