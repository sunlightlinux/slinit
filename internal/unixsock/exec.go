package unixsock

import (
	"os"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// ReleaseSockets closes, in the background, the sockets of this process that
// an execve would close, for a process about to make one: nothing may use
// them any more. Settle waits for the closes. In the place of each is
// /dev/null, so its number is not taken meanwhile. The descriptors in keep
// stay: they are made for the exec, and are close-on-exec until then.
func ReleaseSockets(keep ...int) {
	null, err := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return
	}
	defer unix.Close(null)
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return
	}
	for _, e := range entries {
		fd, err := strconv.Atoi(e.Name())
		if err != nil || fd == null || slices.Contains(keep, fd) {
			continue
		}
		if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
			continue
		}
		if _, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE); err != nil {
			continue
		}
		dup, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3)
		for i := 0; err == unix.EMFILE && i < 100; i++ { // those before it are being closed
			time.Sleep(time.Millisecond)
			dup, err = unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 3)
		}
		if err != nil {
			continue
		}
		// The number may be another file's by now, one just opened.
		if sameSocket(fd, dup) {
			_ = unix.Dup3(null, fd, unix.O_CLOEXEC)
		}
		socketCloses.run(func() { nudged(func() { unix.Close(dup) }) })
	}
}

// sameSocket reports whether both descriptors are of one socket.
func sameSocket(a, b int) bool {
	var x, y unix.Stat_t
	return unix.Fstat(a, &x) == nil && unix.Fstat(b, &y) == nil &&
		x.Mode&unix.S_IFMT == unix.S_IFSOCK && x.Dev == y.Dev && x.Ino == y.Ino
}

// Settle waits, at most limit, until no close and no receive that this
// package made apart is under way, and reports whether that is so.
func Settle(limit time.Duration) bool {
	for end := time.Now().Add(limit); ; time.Sleep(time.Millisecond) {
		if receivedCloses.idle() && socketCloses.idle() && apartReads.Load() == 0 {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}
