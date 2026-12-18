// Package unixsock holds what slinit's own AF_UNIX listeners have in
// common.
package unixsock

import (
	"syscall"

	"golang.org/x/sys/unix"
)

// RefuseFDs makes the kernel refuse descriptors sent to a socket that has
// no use for them (SO_PASSRIGHTS off, Linux 6.16); a socket accepted from
// it refuses them too. The sender gets EPERM.
//
// Without it they are queued with the message, and it is the reader that
// closes them: that can block for good, on a TCP socket with unsent data
// and an endless SO_LINGER, and with it the goroutine that reads for
// everybody. systemd refuses them on its sockets as well.
//
// Best effort: on an older kernel nothing changes.
func RefuseFDs(c syscall.Conn) {
	rc, err := c.SyscallConn()
	if err != nil {
		return
	}
	_ = rc.Control(func(fd uintptr) {
		_ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSRIGHTS, 0)
	})
}

// RefusesFDs reports whether the socket refuses descriptors, and whether
// the kernel can: for the tests of the packages that call RefuseFDs.
func RefusesFDs(c syscall.Conn) (refuses, supported bool) {
	rc, err := c.SyscallConn()
	if err != nil {
		return false, false
	}
	_ = rc.Control(func(fd uintptr) {
		v, err := unix.GetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSRIGHTS)
		refuses, supported = err == nil && v == 0, err == nil
	})
	return refuses, supported
}
