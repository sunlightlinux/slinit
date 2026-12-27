// Package safepath resolves directories for a privileged caller (tmpfiles,
// checkpath) without letting a less-privileged user steer it with a
// symlink. Resolution walks one component at a time, each opened with
// O_PATH|O_NOFOLLOW relative to the directory before it, and the caller
// gets back a descriptor to work relative to (mkdirat, unlinkat, openat
// with O_NOFOLLOW), so nothing is looked up by path again afterwards.
//
// The symlink rule is systemd's CHASE_SAFE (src/basic/chase.c) plus the
// owner check of fs.protected_symlinks:
//
//   - Every step from a directory to an entry in it (directory or
//     symlink), and from a symlink to "/" when its target is absolute, is
//     an unsafe transition if the thing stepped from is owned by a
//     non-root user and the thing stepped to has a different owner. An
//     unsafe transition is refused. So a user can redirect a lookup only
//     within what that user owns, never back into root's files.
//   - A symlink is followed only if it is owned by root or by the owner
//     of the directory that holds it. A user's link in root's /tmp is
//     refused.
//
// Root-owned links in root-owned directories, such as /var/run -> /run or
// the /sys/class symlinks, are followed as before.
package safepath

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// maxFollow bounds symlink expansions, as the kernel's 40 does.
const maxFollow = 32

// HardlinksProtected reports whether fs.protected_hardlinks is on. With
// it on, a user cannot hard-link a file they could not already write, so
// a hard link in their directory is harmless; with it off, a link to
// /etc/shadow would have root change /etc/shadow. Unreadable counts as
// off, as in systemd. Tests replace it.
var HardlinksProtected = func() bool {
	b, err := os.ReadFile("/proc/sys/fs/protected_hardlinks")
	return err == nil && strings.TrimSpace(string(b)) == "1"
}

// OpenDir opens dir as an O_PATH directory descriptor under the rule above.
func OpenDir(dir string) (int, error) {
	return chase(dir, false, 0, 0, false)
}

// OpenParent opens path's parent directory as OpenDir does and returns it
// with the final component, which the caller opens or creates relative to
// the descriptor without following it.
func OpenParent(path string) (int, string, error) {
	return openParent(path, false, 0)
}

// MkdirParent is OpenParent that creates missing parents with perm.
func MkdirParent(path string, perm uint32) (int, string, error) {
	return openParent(path, true, perm)
}

func openParent(path string, create bool, perm uint32) (int, string, error) {
	return openParentFor(path, create, perm, 0, false)
}

func openParentFor(path string, create bool, perm, self uint32, descend bool) (int, string, error) {
	// Clean first: for "/var/lib/xkb/" Base is "xkb" but Dir is
	// "/var/lib/xkb", so the entry was created as /var/lib/xkb/xkb.
	// tmpfiles.d lines with a trailing slash are common.
	path = filepath.Clean(path)
	name := filepath.Base(path)
	if name == "/" || name == "." || name == ".." {
		return -1, "", &os.PathError{Op: "open parent", Path: path, Err: unix.EINVAL}
	}
	fd, err := chase(filepath.Dir(path), create, perm, self, descend)
	return fd, name, err
}

// chase resolves path under the rule in the package comment. With
// descend (the *For entry points), a plain descent may also step from a
// directory any user owns into a directory root or self owns: the step
// into a named component of the configured path, not "..", while no
// symlink owned by a user other than root or self has been followed and
// no ".." has been taken out of such a user's directory (tainted). A
// directory root made inside a service user's directory (a socket's
// directory under its state-directory), or a container root's directory
// under one the namespace sees as the overflow uid, is then reached,
// while a user's link or ".." that walks back into root's files is
// still refused, as is a third user's directory inside a user's, or a
// directory on FUSE (onFUSE).
func chase(path string, create bool, perm, self uint32, descend bool) (int, error) {
	fail := func(err error) (int, error) {
		return -1, &os.PathError{Op: "resolve", Path: path, Err: err}
	}
	start := "."
	if filepath.IsAbs(path) {
		start = "/"
	}
	fd, err := unix.Open(start, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fail(err)
	}
	var cur unix.Stat_t
	if err := unix.Fstat(fd, &cur); err != nil {
		unix.Close(fd)
		return fail(err)
	}
	todo := strings.Split(path, "/")
	follows := 0
	tainted := false
	trusted := func(uid uint32) bool { return uid == 0 || uid == self }
	for len(todo) > 0 {
		comp := todo[0]
		todo = todo[1:]
		if comp == "" || comp == "." {
			continue
		}
		// ".." out of a user's directory leads where that user's renames
		// put it: neither this step (an unsafe one is refused, as
		// tainted denies the plain descent) nor any later one descends.
		if comp == ".." && !trusted(cur.Uid) {
			tainted = true
		}
		child, err := unix.Openat(fd, comp, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err == unix.ENOENT && create && comp != ".." {
			if err = unix.Mkdirat(fd, comp, perm); err == nil || err == unix.EEXIST {
				child, err = unix.Openat(fd, comp, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			}
		}
		if err != nil {
			unix.Close(fd)
			return fail(err)
		}
		if afterStepHook != nil {
			afterStepHook(comp)
		}
		var st unix.Stat_t
		if err := unix.Fstat(child, &st); err != nil {
			unix.Close(child)
			unix.Close(fd)
			return fail(err)
		}
		// Only asked for an unsafe transition: onFUSE costs a syscall.
		plainDescent := func() bool {
			return descend && !tainted &&
				st.Mode&unix.S_IFMT == unix.S_IFDIR && trusted(st.Uid) && !onFUSE(child)
		}
		if unsafeTransition(cur.Uid, st.Uid, self) && !plainDescent() {
			unix.Close(child)
			unix.Close(fd)
			return fail(refusal(descend, st.Mode&unix.S_IFMT == unix.S_IFLNK,
				"unsafe transition at %q (owner %d to %d)", comp, cur.Uid, st.Uid))
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			unix.Close(fd)
			fd, cur = child, st
		case unix.S_IFLNK:
			// The target of the link that was looked at, not of what has
			// its name by now.
			target, targetErr := readlinkat(child, "")
			unix.Close(child)
			if st.Uid != 0 && st.Uid != self && st.Uid != cur.Uid {
				unix.Close(fd)
				return fail(refusal(descend, true,
					"refusing symlink %q owned by %d in a directory owned by %d", comp, st.Uid, cur.Uid))
			}
			// Root's link with a second name, in a directory others can
			// write, may be a link from elsewhere that a user hard-linked
			// here: with fs.protected_hardlinks off nothing stops them,
			// and the new name keeps root as its owner. The rule is that
			// narrow on purpose: a root link with one name is followed in
			// such a directory (sticky /tmp, root:foo 0770) as before. A
			// user who can write two non-sticky directories can still move
			// root's link from one to the other with rename(2); keeping
			// links out of directories others can write is the admin's.
			if trusted(st.Uid) && cur.Mode&0o022 != 0 && !HardlinksProtected() {
				if st.Nlink > 1 {
					unix.Close(fd)
					return fail(refusal(descend, true,
						"refusing symlink %q with %d hard links in a directory others can write (fs.protected_hardlinks is off)",
						comp, st.Nlink))
				}
				sole, err := soleNameAtOnce(fd, comp, &st)
				if err != nil {
					unix.Close(fd)
					return fail(fmt.Errorf("symlink %q: %w", comp, err))
				}
				if !sole {
					unix.Close(fd)
					return fail(refusal(descend, true,
						"symlink %q changed its names while it was looked at (fs.protected_hardlinks is off)", comp))
				}
			}
			if !trusted(st.Uid) {
				tainted = true
			}
			if follows++; follows > maxFollow {
				unix.Close(fd)
				return fail(unix.ELOOP)
			}
			if targetErr != nil {
				unix.Close(fd)
				return fail(targetErr)
			}
			if filepath.IsAbs(target) {
				unix.Close(fd)
				if fd, err = unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0); err != nil {
					return fail(err)
				}
				var root unix.Stat_t
				if err := unix.Fstat(fd, &root); err != nil {
					unix.Close(fd)
					return fail(err)
				}
				if unsafeTransition(st.Uid, root.Uid, self) {
					unix.Close(fd)
					return fail(refusal(descend, true,
						"unsafe transition: symlink %q owned by %d points to %q", comp, st.Uid, target))
				}
				cur = root
			}
			// A relative target resolves from the directory holding
			// the link, which stays cur, as in systemd.
			todo = append(strings.Split(target, "/"), todo...)
		default:
			unix.Close(child)
			unix.Close(fd)
			return fail(unix.ENOTDIR)
		}
	}
	return fd, nil
}

// refusal is the error for a step chase refuses. For the *For entry
// points (descend), whose paths an administrator wrote into a service's
// configuration, it says what to change there.
func refusal(descend, link bool, format string, a ...any) error {
	err := fmt.Errorf(format, a...)
	switch {
	case !descend:
		return err
	case link:
		// A link a user can write next to, even root's, is refused: with
		// fs.protected_hardlinks off any root-owned link can be
		// hard-linked into the user's directory, so its owner proves
		// nothing there.
		return fmt.Errorf("%w; name the link's target in the configuration, "+
			"or keep the link in a directory only root can write", err)
	default:
		return fmt.Errorf("%w; a step out of a user's files into another owner's "+
			"(another user's directory, one on FUSE, or root's after that user's link "+
			"or \"..\") is refused: name a path that does not take it", err)
	}
}

// onFUSE reports whether fd is on a FUSE filesystem, or cannot be told
// not to be. Its daemon reports whatever owner it likes, so a FUSE mount
// a user made (with user_allow_other) can show a directory "owned by
// root" below the user's own: such an owner proves nothing, and chase
// grants no plain descent into it. A root-made tmpfs or disk mounted
// below a user's directory reports the owner the kernel keeps, so a
// different device alone is not refused. Tests replace it.
var onFUSE = func(fd int) bool {
	var sfs unix.Statfs_t
	return unix.Fstatfs(fd, &sfs) != nil || sfs.Type == unix.FUSE_SUPER_MAGIC
}

// unsafeTransition is systemd's uid_unsafe_transition: stepping from
// something root owns is always fine, otherwise the owner must not change.
// self is a second uid trusted as root is (see OpenParentFor); 0 when only
// root is.
func unsafeTransition(from, to, self uint32) bool {
	return from != 0 && from != self && from != to
}

// afterStepHook, when set, runs right after chase opened a component: the
// tests change its name there.
var afterStepHook func(comp string)

func readlinkat(dirfd int, name string) (string, error) {
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(dirfd, name, buf)
	if err != nil {
		return "", err
	}
	if n == 0 || n >= len(buf) {
		return "", unix.EINVAL
	}
	return string(buf[:n]), nil
}
