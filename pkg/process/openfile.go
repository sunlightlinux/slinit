package process

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// openConfiguredFile opens the path in e per the systemd OpenFile=
// semantics. Options is a comma-separated list; recognised tokens:
//
//	read-only   — O_RDONLY (default is O_RDWR|O_CREATE).
//	append      — O_APPEND (with default write flags).
//	truncate    — O_TRUNC on open (with default write flags).
//	graceful    — treat "open failed" as non-fatal: the parent
//	              substitutes /dev/null so ExtraFiles keeps the fd
//	              slot stable. Systemd's exact semantics.
//
// Unknown tokens are refused so a typo surfaces at start time rather
// than silently downgrading protection.
//
// A Unix socket at the path is connected to, as systemd does: the service
// gets the connection, shut down for writing with read-only.
func openConfiguredFile(e OpenFileEntry) (*os.File, error) {
	flags := os.O_RDWR | os.O_CREATE
	graceful := false
	for _, tok := range splitOpenFileOptions(e.Options) {
		switch tok {
		case "":
			continue
		case "read-only":
			flags = os.O_RDONLY
		case "append":
			flags = (flags &^ (os.O_RDWR | os.O_RDONLY)) | os.O_WRONLY | os.O_APPEND | os.O_CREATE
		case "truncate":
			flags = (flags &^ os.O_APPEND) | os.O_TRUNC
		case "graceful":
			graceful = true
		default:
			return nil, fmt.Errorf("unknown option %q (accepted: read-only, append, truncate, graceful)", tok)
		}
	}
	// O_NONBLOCK so a FIFO at the path cannot block PID 1 in open()
	// waiting for its other end; FIFOs and sockets are legitimate
	// targets, so they are not refused. The service gets the fd back
	// in blocking mode, as a plain open would have given it.
	fd, err := unix.Open(e.Path, flags|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o644)
	if err == nil {
		if err = unix.SetNonblock(fd, false); err != nil {
			unix.Close(fd)
		}
	}
	if err == unix.ENXIO || err == unix.EOPNOTSUPP { // what open(2) says of a socket
		if sock, isSock, serr := connectUnix(e.Path, flags&os.O_RDWR == 0 && flags&os.O_WRONLY == 0); isSock {
			fd, err = sock, serr
		}
	}
	if err != nil {
		if graceful {
			return os.Open("/dev/null")
		}
		return nil, &os.PathError{Op: "open", Path: e.Path, Err: err}
	}
	return os.NewFile(uintptr(fd), e.Path), nil
}

// connectUnix connects to the Unix socket at path, a stream, datagram or
// sequential-packet one. isSock is false when there is no socket there.
// The connect never waits: PID 1 cannot, for a service that does not
// accept. EAGAIN then says that its backlog is full.
func connectUnix(path string, readOnly bool) (fd int, isSock bool, err error) {
	// Held by descriptor, so that the socket found is the one connected to,
	// and a path longer than a socket address can be used.
	ofd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, false, err
	}
	defer unix.Close(ofd)
	var st unix.Stat_t
	if err := unix.Fstat(ofd, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return -1, false, err
	}
	addr := &unix.SockaddrUnix{Name: "/proc/self/fd/" + strconv.Itoa(ofd)}
	for _, typ := range []int{unix.SOCK_STREAM, unix.SOCK_DGRAM, unix.SOCK_SEQPACKET} {
		fd, err = unix.Socket(unix.AF_UNIX, typ|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
		if err != nil {
			return -1, true, err
		}
		if err = unix.Connect(fd, addr); err == nil {
			if readOnly {
				err = unix.Shutdown(fd, unix.SHUT_WR)
			}
			if err == nil {
				err = unix.SetNonblock(fd, false)
			}
		}
		if err == nil {
			return fd, true, nil
		}
		unix.Close(fd)
		if err != unix.EPROTOTYPE {
			break
		}
	}
	return -1, true, err
}

func splitOpenFileOptions(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	for i, p := range parts {
		parts[i] = strings.TrimSpace(p)
	}
	return parts
}
