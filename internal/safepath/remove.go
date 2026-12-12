package safepath

import (
	"os"

	"golang.org/x/sys/unix"
)

// RemoveAllAt removes name in dirfd and everything below it, as
// systemd's rm_rf: by descriptor, a symlink removed and never followed,
// and a directory that is a mount point, or on another device than name,
// left with all that is in it (the directories above it then stay too,
// not empty, and that is reported). os.Root.RemoveAll, which this
// replaces in the tools, goes into a mount below the directory and
// empties the file system mounted there.
func RemoveAllAt(dirfd int, name string) error {
	var sx unix.Statx_t
	if err := unix.Statx(dirfd, name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, unix.STATX_TYPE, &sx); err != nil {
		return err
	}
	if sx.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unix.Unlinkat(dirfd, name, 0)
	}
	first := removeChildren(dirfd, name, sx.Dev_major, sx.Dev_minor, true)
	if err := unix.Unlinkat(dirfd, name, unix.AT_REMOVEDIR); err != nil && first == nil {
		first = err
	}
	return first
}

// RemoveContentsAt empties the directory name in dirfd, which stays, as
// RemoveAllAt removes what is below it. name may be "." for dirfd
// itself (an O_PATH descriptor will do).
func RemoveContentsAt(dirfd int, name string) error {
	var sx unix.Statx_t
	if err := unix.Statx(dirfd, name, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, unix.STATX_TYPE, &sx); err != nil {
		return err
	}
	if sx.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unix.ENOTDIR
	}
	return removeChildren(dirfd, name, sx.Dev_major, sx.Dev_minor, true)
}

// removeChildren empties the directory name in dirfd, staying on the
// device major:minor. Below the top, the directory opened is checked
// again: one swapped in after the stat that is a mount point, or on
// another device, is left.
func removeChildren(dirfd int, name string, major, minor uint32, top bool) error {
	fd, err := unix.Openat(dirfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var sx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_TYPE, &sx); err != nil {
		return err
	}
	if sx.Dev_major != major || sx.Dev_minor != minor || (!top && isMountRoot(&sx)) {
		return nil
	}
	names, err := f.Readdirnames(-1)
	if err != nil {
		return err
	}
	var first error
	for _, n := range names {
		var sx unix.Statx_t
		err := unix.Statx(fd, n, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, unix.STATX_TYPE, &sx)
		switch {
		case err == unix.ENOENT:
			continue
		case err != nil:
		case sx.Mode&unix.S_IFMT != unix.S_IFDIR:
			err = unix.Unlinkat(fd, n, 0)
		case isMountRoot(&sx) || sx.Dev_major != major || sx.Dev_minor != minor:
			continue // rm_rf: "Stop at mount points"
		default:
			if beforeDescendHook != nil {
				beforeDescendHook(n)
			}
			err = removeChildren(fd, n, major, minor, false)
			if rerr := unix.Unlinkat(fd, n, unix.AT_REMOVEDIR); err == nil {
				err = rerr
			}
		}
		if err != nil && err != unix.ENOENT && first == nil {
			first = err
		}
	}
	return first
}

// beforeDescendHook, when set, runs between the stat that found a
// directory to descend into and its open: tests mount something there in
// exactly that window.
var beforeDescendHook func(name string)

// isMountRoot reports a statx result that is the root of a mount; a
// bind mount from the same file system included, which the device
// number alone does not show.
func isMountRoot(sx *unix.Statx_t) bool {
	return sx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT != 0 && sx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
}
