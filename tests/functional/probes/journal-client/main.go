// journal-client talks to systemd-journald's client sockets as libsystemd
// does, which the test VM does not have: case 613.
//
//	journal-client native SOCKET   sends stdin as one datagram
//	journal-client memfd SOCKET    sends stdin in a sealed memfd
//	journal-client stream SOCKET   copies stdin to a stream connection
package main

import (
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: journal-client native|memfd|stream SOCKET")
		os.Exit(2)
	}
	if err := send(os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, "journal-client:", err)
		os.Exit(1)
	}
}

func send(how, path string) error {
	if how == "stream" {
		conn, err := net.Dial("unix", path)
		if err != nil {
			return err
		}
		if _, err := io.Copy(conn, os.Stdin); err != nil {
			return err
		}
		return conn.Close()
	}
	data, err := io.ReadAll(os.Stdin)
	if err != nil {
		return err
	}
	var oob []byte
	if how == "memfd" {
		fd, err := unix.MemfdCreate("journal", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
		if err != nil {
			return err
		}
		f := os.NewFile(uintptr(fd), "memfd")
		if _, err := f.Write(data); err != nil {
			return err
		}
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS,
			unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL); err != nil {
			return err
		}
		data, oob = nil, unix.UnixRights(fd)
	}
	sock, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	if err := unix.Sendmsg(sock, data, oob, &unix.SockaddrUnix{Name: path}, 0); err != nil {
		return err
	}
	time.Sleep(time.Second) // the name of a sender that is gone is not stored
	return nil
}
