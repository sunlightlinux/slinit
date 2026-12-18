package process

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dirtrust"
	"github.com/sunlightlinux/slinit/internal/safepath"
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
// os.RemoveAll does (a symlink inside is removed as a link, a missing
// directory is no error), but what is mounted inside is left, which is an
// error, as systemd leaves it; os.RemoveAll empties it, and that may be
// somebody's disk. And by descriptor: the base is opened by path, every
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
	mounted, err := safepath.RemoveTreeAt(fd, comps[len(comps)-1])
	switch {
	case err == nil || errors.Is(err, unix.ENOENT):
		return nil
	case mounted != "":
		return fmt.Errorf("remove %s: %q below it is a mount point, left with what is in it: %w", d.Path, mounted, err)
	}
	return &os.PathError{Op: "remove", Path: d.Path, Err: err}
}
