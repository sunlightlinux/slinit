package safepath

import (
	"strconv"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Fchown gives the inode fd refers to (an O_PATH descriptor included)
// the owner uid and group gid, -1 leaving either as it is:
// fchownat(fd, "", ..., AT_EMPTY_PATH), as systemd-tmpfiles chowns. It
// needs no /proc, which a chroot at image build time often lacks.
func Fchown(fd, uid, gid int) error {
	return unix.Fchownat(fd, "", uid, gid, unix.AT_EMPTY_PATH)
}

// Fchmod sets the mode of the inode fd refers to, an O_PATH descriptor
// included, as systemd's fchmod_opath: fchmod(2) for an open file, else
// fchmodat2(2) with AT_EMPTY_PATH (Linux 6.6), and only where that
// system call is missing or filtered (ENOSYS, EPERM) chmod(2) on
// /proc/self/fd/N.
func Fchmod(fd int, mode uint32) error {
	err := unix.Fchmod(fd, mode)
	if err != unix.EBADF { // an O_PATH descriptor
		return err
	}
	empty := [1]byte{}
	_, _, errno := unix.Syscall6(unix.SYS_FCHMODAT2, uintptr(fd), uintptr(unsafe.Pointer(&empty[0])),
		uintptr(mode), unix.AT_EMPTY_PATH, 0, 0)
	if errno == 0 {
		return nil
	}
	if errno != unix.ENOSYS && errno != unix.EPERM {
		return errno
	}
	return unix.Chmod("/proc/self/fd/"+strconv.Itoa(fd), mode)
}
