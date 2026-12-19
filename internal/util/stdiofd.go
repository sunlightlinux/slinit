package util

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// CloexecFrom sets FD_CLOEXEC on every descriptor >= first, so that a
// program started from here does not inherit them: close_range(2) with
// CLOSE_RANGE_CLOEXEC (Linux 5.11), else one fcntl per entry in
// /proc/self/fd.
func CloexecFrom(first int) error {
	if unix.CloseRange(uint(first), ^uint(0), unix.CLOSE_RANGE_CLOEXEC) == nil {
		return nil
	}
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, e := range entries {
		fd, err := strconv.Atoi(e.Name())
		if err != nil || fd < first {
			continue
		}
		// EBADF: the descriptor ReadDir itself used, closed by now.
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, unix.FD_CLOEXEC); err != nil && err != unix.EBADF {
			return &os.PathError{Op: "fcntl", Path: "/proc/self/fd/" + e.Name(), Err: err}
		}
	}
	return nil
}

// OpenNonblock opens path without waiting for the other end of a FIFO,
// or a modem's carrier, and returns a blocking descriptor, fit for a
// program's stdin, stdout or stderr. A FIFO nobody reads fails with
// ENXIO when opened for writing.
func OpenNonblock(path string, flags int, perm uint32) (*os.File, error) {
	fd, err := unix.Open(path, flags|unix.O_NONBLOCK|unix.O_CLOEXEC, perm)
	if err == nil {
		if err = unix.SetNonblock(fd, false); err != nil {
			unix.Close(fd)
		}
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(fd), path), nil
}
