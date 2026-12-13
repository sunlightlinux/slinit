package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/safepath"
)

// The sandbox mounts on paths an administrator wrote into a service's
// configuration, as root, while a component of such a path may belong
// to the service's own user (a temporary-filesystem below its state
// directory). That user could replace the component with a symbolic
// link, and the next start mounted where the link led: an empty tmpfs
// over /etc, the service's own directory bound over it, a directory
// created in it. So no mount here is made on a path as written.
//
// A configured path is resolved once, by resolvePath, under the rule of
// internal/safepath (systemd's CHASE_SAFE with the owner check of
// fs.protected_symlinks): one component at a time, by descriptor, a link
// followed only when root owns it, or the owner of the directory holding
// it does and it does not lead out of that owner's files. What comes
// back is the path without links. Every mount is then made by
// mountOn/bindOn, which open that path again without following any link
// at all and hand mount(2) the descriptor: a component replaced since by
// a link is refused, and one replaced by a directory is that user's own.

// procFD is the path mount(2) is given for an open descriptor.
func procFD(fd int) string { return "/proc/self/fd/" + strconv.Itoa(fd) }

// errNoProc fails a start whose sandbox has no /proc to work with. It
// wraps no errno: a missing /proc must never be taken for a missing
// path, which several settings skip.
var errNoProc = errors.New("/proc is not mounted, and the sandbox needs it " +
	"(mounts are made on /proc/self/fd/N, and the mount table is read there): " +
	"the service is not started without the protection it asks for")

// requireProc reports errNoProc when /proc/self/fd cannot be used.
func requireProc() error {
	var st unix.Stat_t
	if err := unix.Stat("/proc/self/fd", &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return errNoProc
	}
	return nil
}

// resolvePath returns the path of the object a configured path names,
// free of symbolic links, resolved under the safepath rule. With mkdir
// the directories missing on the way are made (0755), each by mkdirat in
// the one before it. A path that does not exist is an error wrapping
// ENOENT; a link the rule refuses is one naming the link.
func resolvePath(path string, mkdir bool) (string, error) {
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("%q is not an absolute path", path)
	}
	if err := requireProc(); err != nil {
		return "", err
	}
	// A plain lookup first, its result unused: it triggers an automount
	// point on the way, which the O_PATH walk below passes without
	// triggering (open(2)), finding nothing under it. It follows links,
	// but looks up and nothing more.
	var st unix.Stat_t
	_ = unix.Stat(path, &st)
	self := uint32(os.Geteuid())
	fd, err := safepath.OpenFor(path, self)
	if mkdir && errors.Is(err, unix.ENOENT) {
		fd, err = safepath.MkdirOpenFor(path, 0o755, self)
	}
	if err != nil {
		return "", err
	}
	defer unix.Close(fd)
	real, err := os.Readlink(procFD(fd))
	if err != nil {
		// %v, not %w: this ENOENT is /proc's, not the path's.
		return "", fmt.Errorf("%s: %v: %w", path, err, errNoProc)
	}
	if !strings.HasPrefix(real, "/") || strings.HasSuffix(real, " (deleted)") {
		return "", fmt.Errorf("%s: resolves to %q, which is no path", path, real)
	}
	return real, nil
}

// resolveExisting is resolvePath for a path that may be missing: ok is
// false, with no error, when it is.
func resolveExisting(path string) (real string, ok bool, err error) {
	real, err = resolvePath(path, false)
	if errors.Is(err, unix.ENOENT) {
		return "", false, nil
	}
	return real, err == nil, err
}

// openNoFollow opens the object at path, which must be free of symbolic
// links (a path resolvePath returned, or a mount point as mountinfo
// lists it), as an O_PATH descriptor: one component at a time, each
// O_NOFOLLOW. A link met on the way was put there since the path was
// resolved, and is refused (ELOOP).
func openNoFollow(path string) (int, error) {
	if !strings.HasPrefix(path, "/") {
		return -1, &os.PathError{Op: "open", Path: path, Err: unix.EINVAL}
	}
	return walkNoFollow("/", strings.Trim(path, "/"), false, false)
}

// walkNoFollow opens rel below root (opened as given) without following
// a symbolic link in rel. With mkdir the components that are missing are
// made (0755); with dir the last one must be a directory, as the ones
// before it must.
func walkNoFollow(root, rel string, mkdir, dir bool) (int, error) {
	fd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, &os.PathError{Op: "open", Path: root, Err: err}
	}
	var comps []string
	for _, c := range strings.Split(rel, "/") {
		if c != "" && c != "." {
			comps = append(comps, c)
		}
	}
	for i, c := range comps {
		if c == ".." {
			unix.Close(fd)
			return -1, &os.PathError{Op: "open", Path: c, Err: unix.EINVAL}
		}
		flags := unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC
		if dir || i < len(comps)-1 {
			flags |= unix.O_DIRECTORY
		}
		nfd, err := unix.Openat(fd, c, flags, 0)
		if err == unix.ENOENT && mkdir {
			if err = unix.Mkdirat(fd, c, 0o755); err == nil || err == unix.EEXIST {
				nfd, err = unix.Openat(fd, c, flags, 0)
			}
		}
		if err == nil && flags&unix.O_DIRECTORY == 0 {
			// O_PATH|O_NOFOLLOW opens a link itself.
			var st unix.Stat_t
			if err = unix.Fstat(nfd, &st); err == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
				err = unix.ELOOP
			}
			if err != nil {
				unix.Close(nfd)
			}
		}
		if err == unix.ENOTDIR {
			// A link where a directory was: say so.
			var st unix.Stat_t
			if unix.Fstatat(fd, c, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
				err = unix.ELOOP
			}
		}
		unix.Close(fd)
		if err != nil {
			if err == unix.ELOOP {
				return -1, fmt.Errorf("%s: %w: a symbolic link is there now, and is not followed", c, err)
			}
			return -1, fmt.Errorf("%s: %w", c, err)
		}
		fd = nfd
	}
	return fd, nil
}

// mountOn is mount(2) with target, a path free of links, opened by
// openNoFollow and named to the kernel by descriptor.
func mountOn(source, target, fstype string, flags uintptr, data string) error {
	if err := requireProc(); err != nil {
		return err
	}
	fd, err := openNoFollow(target)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Mount(source, procFD(fd), fstype, flags, data)
}

// bindOn binds src on dst with flags (MS_BIND, and MS_REC or not), both
// paths free of links and both named to the kernel by descriptor.
func bindOn(src, dst string, flags uintptr) error {
	if err := requireProc(); err != nil {
		return err
	}
	sfd, err := openNoFollow(src)
	if err != nil {
		return err
	}
	defer unix.Close(sfd)
	dfd, err := openNoFollow(dst)
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	return unix.Mount(procFD(sfd), procFD(dfd), "", flags, "")
}

// isDirAt reports whether the link-free path names a directory.
func isDirAt(path string) (bool, error) {
	fd, err := openNoFollow(path)
	if err != nil {
		return false, err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return false, err
	}
	return st.Mode&unix.S_IFMT == unix.S_IFDIR, nil
}
