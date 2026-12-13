package safepath

import (
	"fmt"
	"os"
	"strings"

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
// path. Unlike OpenParent, they also allow a plain descent into a
// directory root or self owns from one another user owns (see chase).

// OpenParentFor is OpenParent with self trusted as root is.
func OpenParentFor(path string, self uint32) (int, string, error) {
	return openParentFor(path, false, 0, self, true)
}

// MkdirParentFor is MkdirParent with self trusted as root is.
func MkdirParentFor(path string, perm, self uint32) (int, string, error) {
	return openParentFor(path, true, perm, self, true)
}

// MkdirAllFor is os.MkdirAll(dir, perm) under the rule: each missing
// component is made with mkdirat relative to the one before it, and a
// symlink the rule refuses fails the call.
func MkdirAllFor(dir string, perm, self uint32) error {
	fd, err := MkdirOpenFor(dir, perm, self)
	if err != nil {
		return err
	}
	unix.Close(fd)
	return nil
}

// MkdirOpenFor is MkdirAllFor that returns the directory, as an O_PATH
// descriptor the caller owns: what was made, or found, is then used by
// descriptor and not looked up by its path a second time.
func MkdirOpenFor(dir string, perm, self uint32) (int, error) {
	return chase(dir, true, perm, self, true, false)
}

// OpenFor opens path, a directory or anything else, as an O_PATH
// descriptor under the rule, self trusted as root is, for a caller
// that mounts on it or binds it: slinit-runner's sandbox, whose paths
// an administrator names but whose components a service's user may
// own. A link in the last component is followed as one in any other.
func OpenFor(path string, self uint32) (int, error) {
	if t := strings.TrimRight(path, "/"); t != "" {
		path = t
	}
	return chase(path, false, 0, self, true, true)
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
	// A hard link a user made, in a directory they can write, to a file
	// they could not write would be appended to and fchown'ed; with
	// fs.protected_hardlinks off nothing stops them making one. That is
	// a directory another user owns, or one that is group- or
	// other-writable whoever owns it (root:foo 0770, sticky /tmp; a
	// POSIX ACL granting write shows in the group bits). checkpath and
	// slinit-tmpfiles refuse every hard-linked file; here one in a
	// directory only root (or self) can write, an administrator's own,
	// keeps working.
	var dst, st unix.Stat_t
	if unix.Fstat(pfd, &dst) == nil &&
		(dst.Uid != 0 && dst.Uid != self || dst.Mode&0o022 != 0) &&
		unix.Fstat(fd, &st) == nil && st.Mode&unix.S_IFMT != unix.S_IFDIR && st.Nlink > 1 &&
		!HardlinksProtected() {
		unix.Close(fd)
		return -1, &os.PathError{Op: "open", Path: path,
			Err: fmt.Errorf("refusing a file with %d hard links in a directory others can write "+
				"(owner %d, mode %#o; fs.protected_hardlinks is off)", st.Nlink, dst.Uid, dst.Mode&0o7777)}
	}
	return fd, nil
}
