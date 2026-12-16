package util

import "golang.org/x/sys/unix"

// Dup2 is dup2(2), which arm64, riscv64 and the other newer
// architectures do not have: package syscall has no Dup2 there, and what
// used it did not compile. dup3 does the same but for oldfd == newfd,
// which it refuses; as with dup2, that is then no change, and an error
// only if the descriptor is not open.
func Dup2(oldfd, newfd int) error {
	if oldfd == newfd {
		_, err := unix.FcntlInt(uintptr(oldfd), unix.F_GETFD, 0)
		return err
	}
	for {
		// EBUSY: a race with an open(2) that is getting newfd.
		if err := unix.Dup3(oldfd, newfd, 0); err != unix.EINTR && err != unix.EBUSY {
			return err
		}
	}
}
