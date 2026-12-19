// bind-unspec binds an IPv4 TCP socket to a port through a sockaddr of the
// family named first, "inet" or "unspec", and prints "bound" or the errno.
// The kernel takes an AF_UNSPEC address with 0.0.0.0 for an AF_INET one;
// no tool of the test image binds that way. For 438-socket-bind-unspec.
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"unsafe"

	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: bind-unspec inet|unspec PORT")
		os.Exit(2)
	}
	port, err := strconv.ParseUint(os.Args[2], 10, 16)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	sa := unix.RawSockaddrInet4{Family: unix.AF_INET}
	if os.Args[1] == "unspec" {
		sa.Family = unix.AF_UNSPEC
	}
	binary.BigEndian.PutUint16((*[2]byte)(unsafe.Pointer(&sa.Port))[:], uint16(port))
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_STREAM, 0)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	_, _, errno := unix.Syscall(unix.SYS_BIND, uintptr(fd), uintptr(unsafe.Pointer(&sa)), unix.SizeofSockaddrInet4)
	if errno != 0 {
		fmt.Println(unix.ErrnoName(errno))
		return
	}
	fmt.Println("bound")
}
