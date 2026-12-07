package safepath

import (
	"os"

	"golang.org/x/sys/unix"
)

// The *For functions are the ones above for a caller that acts on paths
// named in configuration, such as PID 1 opening a service's log-file or
// binding its socket in a directory the service's user can write. self is
// a uid trusted as root is: a user instance passes its own euid, so a
// link of its own user's is followed as before (that user cannot gain
// anything from fooling itself); PID 1 passes 0 and gets the rule as
// stated in the package comment. A link the rule refuses makes the
// operation fail with an error naming it; there is no fallback to the
// path.

// OpenParentFor is OpenParent with self trusted as root is.
func OpenParentFor(path string, self uint32) (int, string, error) {
	return openParentFor(path, false, 0, self)
}

// MkdirParentFor is MkdirParent with self trusted as root is.
func MkdirParentFor(path string, perm, self uint32) (int, string, error) {
	return openParentFor(path, true, perm, self)
}

// MkdirAllFor is os.MkdirAll(dir, perm) under the rule: each missing
// component is made with mkdirat relative to the one before it, and a
// symlink the rule refuses fails the call.
func MkdirAllFor(dir string, perm, self uint32) error {
	fd, err := chase(dir, true, perm, self)
	if err != nil {
		return err
	}
	unix.Close(fd)
	return nil
}

// OpenFileFor opens path with open(2) flags and perm relative to its
// parent, resolved as OpenParentFor resolves it, never following the
// final component (O_NOFOLLOW and O_CLOEXEC are added). The caller owns
// the returned descriptor. Errors are *os.PathError: op "resolve" with
// the directory for a refused or missing parent, op "open" with path for
// the final component.
func OpenFileFor(path string, flags int, perm, self uint32) (int, error) {
	pfd, name, err := OpenParentFor(path, self)
	if err != nil {
		return -1, err
	}
	defer unix.Close(pfd)
	fd, err := unix.Openat(pfd, name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, perm)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return fd, nil
}
