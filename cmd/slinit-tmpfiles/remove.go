package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sunlightlinux/slinit/internal/safepath"
	"golang.org/x/sys/unix"
)

// The removal D and R do in --remove's pass, after systemd-tmpfiles'
// remove_recursive and dir_cleanup with no age cutoff. Not everything
// below the directory goes: what another line names (literally or by a
// glob, x and X included), a mount point, a file with the sticky bit
// (the XDG_RUNTIME_DIR convention), a live unix socket, a device node,
// what another process holds a BSD lock on, and at the top of a mounted
// filesystem root's lost+found, .journal, aquota.user and aquota.group
// stay. The walk goes by descriptor and never follows a symlink: a link
// is removed, never what it names.

// maxDepth is systemd's MAX_DEPTH: deeper directories are left.
const maxDepth = 256

type cleanup struct {
	keep    func(path string) bool
	sockets map[string]bool // /proc/net/unix's bound paths; nil: unknown
	loaded  bool
}

// emptyDir is D in --remove's pass: what is in the directory goes, the
// directory itself stays as it is. A missing directory is nothing to do;
// a symlink at the path is refused.
func emptyDir(e entry) error {
	pfd, name, err := safepath.OpenParent(e.path)
	if os.IsNotExist(err) || errors.Is(err, unix.ENOTDIR) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	fd, err := unix.Openat(pfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		// A symlink fails O_DIRECTORY|O_NOFOLLOW with ENOTDIR too: it is
		// refused, not taken for a file.
		var st unix.Stat_t
		if unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return fmt.Errorf("refusing to follow a symlink")
		}
		if err == unix.ENOENT || err == unix.ENOTDIR {
			// Nothing to empty, as systemd's opendir_and_stat finds.
			return nil
		}
		return &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	defer unix.Close(fd)
	return newCleanup(e.keep).top(fd, filepath.Clean(e.path))
}

// removeTree is R in --remove's pass: the cleanup below the directory,
// then the directory itself, which stays when something in it stayed.
// Anything but a directory (a symlink included) is removed as it is.
func removeTree(e entry) error {
	pfd, name, err := safepath.OpenParent(e.path)
	if os.IsNotExist(err) || errors.Is(err, unix.ENOTDIR) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	fd, err := unix.Openat(pfd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	switch err {
	case nil:
	case unix.ENOENT:
		return nil
	case unix.ENOTDIR, unix.ELOOP:
		if err := unix.Unlinkat(pfd, name, 0); err != nil && err != unix.ENOENT {
			return &os.PathError{Op: "remove", Path: e.path, Err: err}
		}
		return nil
	default:
		return &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	werr := newCleanup(e.keep).top(fd, filepath.Clean(e.path))
	unix.Close(fd)
	if werr != nil {
		return werr
	}
	if err := unix.Unlinkat(pfd, name, unix.AT_REMOVEDIR); err != nil && err != unix.ENOENT && err != unix.ENOTEMPTY && err != unix.EEXIST {
		return &os.PathError{Op: "remove", Path: e.path, Err: err}
	}
	return nil
}

func newCleanup(keep func(string) bool) *cleanup {
	if keep == nil {
		keep = func(string) bool { return false }
	}
	return &cleanup{keep: keep}
}

// top cleans the directory fd at path, noting whether it is the root of
// a mount, as systemd's opendir_and_stat does.
func (c *cleanup) top(fd int, path string) error {
	var sx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_TYPE, &sx); err != nil {
		return &os.PathError{Op: "stat", Path: path, Err: err}
	}
	return c.dir(fd, path, isMountRoot(&sx), maxDepth)
}

func isMountRoot(sx *unix.Statx_t) bool {
	return sx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT != 0 && sx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
}

// dir removes what may go in the directory dfd (at path); mountpoint is
// whether dfd is the root of a mount, depth how many levels may still be
// entered.
func (c *cleanup) dir(dfd int, path string, mountpoint bool, depth int) error {
	// A descriptor of its own, so reading the names leaves dfd as it is.
	rfd, err := unix.Openat(dfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(rfd), path)
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return &os.PathError{Op: "readdir", Path: path, Err: err}
	}
	var first error
	note := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	for _, n := range names {
		child := filepath.Join(path, n)
		var sx unix.Statx_t
		if err := unix.Statx(dfd, n, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT, unix.STATX_TYPE|unix.STATX_MODE|unix.STATX_UID, &sx); err != nil {
			// Reported, and the walk goes on, as systemd's: FUSE, NFS
			// and SELinux may refuse a stat.
			if err != unix.ENOENT && err != unix.EACCES {
				fmt.Fprintf(os.Stderr, "slinit-tmpfiles: stat %s: %v\n", child, err)
			}
			continue
		}
		if isMountRoot(&sx) || c.keep(child) {
			continue
		}
		typ := uint32(sx.Mode) & unix.S_IFMT
		if typ == unix.S_IFDIR {
			if mountpoint && n == "lost+found" && sx.Uid == 0 {
				continue
			}
			if depth <= 0 {
				fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s: reached the maximum depth; leaving it\n", child)
			} else {
				cfd, err := unix.Openat(dfd, n, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NOATIME, 0)
				if err == unix.EPERM {
					cfd, err = unix.Openat(dfd, n, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
				}
				if err != nil {
					if err != unix.ENOENT {
						note(&os.PathError{Op: "open", Path: child, Err: err})
					}
					continue
				}
				// Held by another process: left, with what is in it.
				if unix.Flock(cfd, unix.LOCK_EX|unix.LOCK_NB) != nil {
					unix.Close(cfd)
					continue
				}
				note(c.dir(cfd, child, false, depth-1))
				unix.Close(cfd)
			}
			// What stayed below it keeps the directory too.
			if err := unix.Unlinkat(dfd, n, unix.AT_REMOVEDIR); err != nil && err != unix.ENOENT && err != unix.ENOTEMPTY && err != unix.EEXIST {
				note(&os.PathError{Op: "remove", Path: child, Err: err})
			}
			continue
		}
		if sx.Mode&unix.S_ISVTX != 0 {
			continue
		}
		if mountpoint && typ == unix.S_IFREG && sx.Uid == 0 &&
			(n == ".journal" || n == "aquota.user" || n == "aquota.group") {
			continue
		}
		if typ == unix.S_IFSOCK && c.socketAlive(child) {
			continue
		}
		if typ == unix.S_IFCHR || typ == unix.S_IFBLK {
			continue
		}
		// A BSD lock another process holds keeps the file; the lock is
		// held across the unlink, as systemd holds it.
		lfd, err := unix.Openat(dfd, n, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NOATIME|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
		if err == unix.EPERM {
			lfd, err = unix.Openat(dfd, n, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
		}
		if err == nil {
			if unix.Flock(lfd, unix.LOCK_EX|unix.LOCK_NB) == unix.EWOULDBLOCK {
				unix.Close(lfd)
				continue
			}
		}
		if err := unix.Unlinkat(dfd, n, 0); err != nil && err != unix.ENOENT {
			note(&os.PathError{Op: "remove", Path: child, Err: err})
		}
		if lfd >= 0 {
			unix.Close(lfd)
		}
	}
	return first
}

// socketAlive reports a socket path some process has bound, by
// /proc/net/unix; when that cannot be read, every socket counts as
// alive, as systemd assumes.
func (c *cleanup) socketAlive(path string) bool {
	if !c.loaded {
		c.loaded = true
		c.sockets = readUnixSockets("/proc/net/unix")
	}
	if c.sockets == nil {
		return true
	}
	return c.sockets[path]
}

// readUnixSockets is the set of paths in a /proc/net/unix listing: the
// rest of each line after its seven fixed fields, spaces included, as
// systemd's load_unix_sockets reads it. nil when it cannot be read or
// is empty (the header is always there): then every socket counts as
// alive.
func readUnixSockets(file string) map[string]bool {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	m := map[string]bool{}
	sc := bufio.NewScanner(f)
	if !sc.Scan() { // the header
		return nil
	}
	for sc.Scan() {
		rest := sc.Text()
		for i := 0; i < 7; i++ {
			rest = strings.TrimLeft(rest, " ")
			j := strings.IndexByte(rest, ' ')
			if j < 0 {
				rest = ""
				break
			}
			rest = rest[j:]
		}
		rest = strings.TrimLeft(rest, " ")
		if strings.HasPrefix(rest, "/") {
			m[filepath.Clean(rest)] = true
		}
	}
	if sc.Err() != nil {
		return nil
	}
	return m
}
