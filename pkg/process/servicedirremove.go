package process

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dirtrust"
)

// serviceDirStrictFrom is the index, among the components of d.Path,
// of the first one below d.Base: from there on the path is the
// service's own, and no symlink in it is followed. Without a base (or
// one d.Path is not under) only the leaf is the service's.
func serviceDirStrictFrom(d ServiceDir) int {
	comps := strings.Split(strings.Trim(filepath.Clean(d.Path), "/"), "/")
	if d.Base != "" {
		if rel, err := filepath.Rel(d.Base, d.Path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return len(comps) - len(strings.Split(rel, "/"))
		}
	}
	return len(comps) - 1
}

// RemoveServiceDir removes a service directory and everything in it, as
// os.RemoveAll does (a symlink inside is removed as a link, a mount
// inside is emptied and then refused with EBUSY, a missing directory is
// no error), but by descriptor: the base is opened by path, every
// component below it with O_NOFOLLOW, and the tree is removed relative
// to the descriptors opened. os.RemoveAll(path) followed a symlink in a
// parent, so a run-as user's link in its own /run/foo (runtime-directory
// = foo foo/a/b, foo/a -> /etc) had PID 1 delete /etc/b at stop.
func RemoveServiceDir(d ServiceDir) error {
	comps := strings.Split(strings.Trim(filepath.Clean(d.Path), "/"), "/")
	strictFrom := serviceDirStrictFrom(d)
	fd, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "remove", Path: d.Path, Err: err}
	}
	defer func() { unix.Close(fd) }()
	for i, c := range comps[:len(comps)-1] {
		flags := unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC
		if i >= strictFrom {
			flags |= unix.O_NOFOLLOW
		}
		nfd, err := unix.Openat(fd, c, flags, 0)
		if err == unix.ENOENT {
			return nil
		}
		if err != nil && i >= strictFrom && dirtrust.FollowBelowBase(fd, c, i, strictFrom, false) {
			nfd, err = unix.Openat(fd, c, flags&^unix.O_NOFOLLOW, 0)
		}
		if err != nil {
			var st unix.Stat_t
			if unix.Fstatat(fd, c, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
				return fmt.Errorf("remove %s: %s is a symbolic link, in the service's own part of the path; not followed",
					d.Path, filepath.Join(append([]string{"/"}, comps[:i+1]...)...))
			}
			return &os.PathError{Op: "remove", Path: d.Path, Err: err}
		}
		unix.Close(fd)
		fd = nfd
	}
	return removeAt(fd, comps[len(comps)-1], d.Path)
}

// removeAt removes name in the directory open at dirfd, and its tree,
// never following a symlink. It goes on past an error, as os.RemoveAll
// does, and returns the first.
func removeAt(dirfd int, name, path string) error {
	var st unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if err == unix.ENOENT {
			return nil
		}
		return &os.PathError{Op: "remove", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		if err := unix.Unlinkat(dirfd, name, 0); err != nil && err != unix.ENOENT {
			return &os.PathError{Op: "remove", Path: path, Err: err}
		}
		return nil
	}
	var first error
	cfd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		first = &os.PathError{Op: "open", Path: path, Err: err}
	} else {
		dir := os.NewFile(uintptr(cfd), path)
		names, err := dir.Readdirnames(-1)
		if err != nil {
			first = err
		}
		for _, n := range names {
			if err := removeAt(cfd, n, filepath.Join(path, n)); err != nil && first == nil {
				first = err
			}
		}
		dir.Close()
	}
	if err := unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR); err != nil && err != unix.ENOENT {
		if first == nil || !errors.Is(err, unix.ENOTEMPTY) {
			return &os.PathError{Op: "remove", Path: path, Err: err}
		}
	}
	return first
}
