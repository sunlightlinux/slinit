package safepath

import (
	"errors"
	"fmt"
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
	fd, err := chase(dir, true, perm, self, true)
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
	return openFileFor(path, flags, perm, self, false)
}

// openFileFor is OpenFileFor; with wait it may wait a little to make sure
// that the file has no name but path (SoleName): not for PID 1.
func openFileFor(path string, flags int, perm, self uint32, wait bool) (int, error) {
	pfd, name, err := OpenParentFor(path, self)
	if err != nil {
		return -1, err
	}
	defer unix.Close(pfd)
	fd, err := unix.Openat(pfd, name, flags|unix.O_NOFOLLOW|unix.O_CLOEXEC, perm)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if afterOpenHook != nil {
		afterOpenHook()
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
	if unix.Fstat(pfd, &dst) != nil || !othersCanWrite(&dst, self) || unix.Fstat(fd, &st) != nil ||
		st.Mode&unix.S_IFMT == unix.S_IFDIR || HardlinksProtected() {
		return fd, nil
	}
	if st.Nlink > 1 {
		unix.Close(fd)
		return -1, &os.PathError{Op: "open", Path: path,
			Err: fmt.Errorf("refusing a file with %d hard links in a directory others can write "+
				"(owner %d, mode %#o; fs.protected_hardlinks is off)", st.Nlink, dst.Uid, dst.Mode&0o7777)}
	}
	// One link, but by this name? It may be gone since the open, and the
	// one left be another file's.
	var sole bool
	if wait {
		sole = SoleName(pfd, name, &st)
	} else if sole, err = soleNameAtOnce(pfd, name, &st); err != nil {
		unix.Close(fd)
		return -1, &os.PathError{Op: "open", Path: path, Err: err}
	}
	if !sole {
		unix.Close(fd)
		return -1, &os.PathError{Op: "open", Path: path,
			Err: errors.New("its names changed while it was looked at (fs.protected_hardlinks is off)")}
	}
	return fd, nil
}

// OthersCanWrite reports whether anybody but root and self can make and
// remove names in the directory dirfd is open on: another user owns it, or
// it is group- or other-writable. Also when it cannot be looked at. An ACL
// that does not show in the mode bits (NFSv4, or one the server keeps) is not
// seen.
func OthersCanWrite(dirfd int, self uint32) bool {
	var st unix.Stat_t
	return unix.Fstat(dirfd, &st) != nil || othersCanWrite(&st, self)
}

func othersCanWrite(dir *unix.Stat_t, self uint32) bool {
	return dir.Uid != 0 && dir.Uid != self || dir.Mode&0o022 != 0
}

// afterOpenHook, when set, runs right after openFileFor opened a file: the
// tests remove its name there.
var afterOpenHook func()

// WriteFileFor replaces the contents of the file at path, made with perm
// if it is not there, opened as OpenFileFor opens it. The file is emptied
// only once that has accepted it: O_TRUNC empties one that is then
// refused. A FIFO nobody reads fails with ENXIO.
func WriteFileFor(path string, data []byte, perm, self uint32) error {
	fd, err := openFileFor(path, unix.O_WRONLY|unix.O_CREAT|unix.O_NONBLOCK, perm, self, true)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	if st, err := f.Stat(); err != nil {
		return err
	} else if st.Mode().IsRegular() { // a FIFO or a device cannot be cut
		if err := f.Truncate(0); err != nil {
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	return f.Close()
}
