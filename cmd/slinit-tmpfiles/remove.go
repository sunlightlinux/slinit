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

// dryWalk is --dry-run for the walk: what would be removed is printed
// ("would remove PATH"), nothing is removed, locked or re-timed, as
// systemd-tmpfiles --dry-run logs "Would remove".
var dryWalk bool

// wouldRemove prints a removal the dry run skips.
func wouldRemove(path string, dir bool) {
	if dir {
		fmt.Printf("would remove directory %s\n", path)
		return
	}
	fmt.Printf("would remove %s\n", path)
}

type cleanup struct {
	keep    func(path string) bool
	sockets map[string]bool // /proc/net/unix's bound paths; nil: unknown
	loaded  bool
	// aged: --clean's walk (clean.go). Only what is older than cutoff
	// by every time ageByFile/ageByDir names goes.
	aged                bool
	cutoff              int64 // nanoseconds since the epoch
	ageByFile, ageByDir ageBy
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
		if dryWalk {
			wouldRemove(e.path, false)
			return nil
		}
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
	if dryWalk {
		wouldRemove(e.path, true)
		return nil
	}
	if err := unix.Unlinkat(pfd, name, unix.AT_REMOVEDIR); err != nil && err != unix.ENOENT && err != unix.ENOTEMPTY && err != unix.EEXIST {
		return &os.PathError{Op: "remove", Path: e.path, Err: err}
	}
	return nil
}

// purgePath is a line's $ in --purge's pass: the path goes as an R
// path does in --remove's, with the same things left in place.
//
// Refused: a path with a .. component, which through a symlink is not
// where it seems to be; and the root directory (and, as for every
// removal, one in which a specifier expanded to nothing: refusesRemoval).
func purgePath(e entry) error {
	for _, c := range strings.Split(e.path, "/") {
		if c == ".." {
			return fmt.Errorf("not purging: the path has a \"..\" component")
		}
	}
	if filepath.Clean(e.path) == "/" {
		return fmt.Errorf("not purging the root directory")
	}
	if err := missingSource(e); err != nil {
		return err
	}
	return removeTree(e)
}

// missingSource skips a C line whose source is missing, in the passes
// that remove, as systemd skips it in every pass: what is at the path did
// not come from this line.
func missingSource(e entry) error {
	if e.kind != "C" {
		return nil
	}
	src := copySource(e)
	_, err := os.Lstat(src)
	if errors.Is(err, os.ErrNotExist) {
		return errSkipped{fmt.Sprintf("source %s does not exist", src)}
	}
	return err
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
	return c.dir(fd, path, isMountRoot(&sx), maxDepth, false, noTime, noTime)
}

// noTime is systemd's NSEC_INFINITY: a time that is not there.
const noTime = int64(-1)

// statxNsec is a statx timestamp in nanoseconds, or noTime when the
// mask says the file system did not give it.
func statxNsec(sx *unix.Statx_t, bit uint32, ts unix.StatxTimestamp) int64 {
	if sx.Mask&bit == 0 {
		return noTime
	}
	return ts.Sec*1e9 + int64(ts.Nsec)
}

func isMountRoot(sx *unix.Statx_t) bool {
	return sx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT != 0 && sx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0
}

// dir removes what may go in the directory dfd (at path); mountpoint is
// whether dfd is the root of a mount, depth how many levels may still be
// entered, keepLevel whether what is directly in it stays (the Age's ~,
// first level only). selfAtime and selfMtime are dfd's own times, put
// back when something was removed, as systemd's dir_cleanup does, so
// cleaning a directory does not make it look new to the level above.
func (c *cleanup) dir(dfd int, path string, mountpoint bool, depth int, keepLevel bool, selfAtime, selfMtime int64) error {
	// A descriptor of its own, so reading the names leaves dfd as it is.
	rfd, err := unix.Openat(dfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOATIME, 0)
	if err == unix.EPERM {
		rfd, err = unix.Openat(dfd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	}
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
	deleted := false
	defer func() {
		if deleted && !dryWalk && (selfAtime != noTime || selfMtime != noTime) {
			ts := []unix.Timespec{{Nsec: unix.UTIME_OMIT}, {Nsec: unix.UTIME_OMIT}}
			if selfAtime != noTime {
				ts[0] = unix.NsecToTimespec(selfAtime)
			}
			if selfMtime != noTime {
				ts[1] = unix.NsecToTimespec(selfMtime)
			}
			if err := unix.UtimesNanoAt(dfd, "", ts, unix.AT_EMPTY_PATH); err != nil {
				fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s: put the times back: %v\n", path, err)
			}
		}
	}()
	for _, n := range names {
		child := filepath.Join(path, n)
		var sx unix.Statx_t
		if err := unix.Statx(dfd, n, unix.AT_SYMLINK_NOFOLLOW|unix.AT_NO_AUTOMOUNT,
			unix.STATX_TYPE|unix.STATX_MODE|unix.STATX_UID|unix.STATX_ATIME|unix.STATX_MTIME|unix.STATX_CTIME|unix.STATX_BTIME, &sx); err != nil {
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
		atime := statxNsec(&sx, unix.STATX_ATIME, sx.Atime)
		mtime := statxNsec(&sx, unix.STATX_MTIME, sx.Mtime)
		ctime := statxNsec(&sx, unix.STATX_CTIME, sx.Ctime)
		btime := statxNsec(&sx, unix.STATX_BTIME, sx.Btime)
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
				if !dryWalk && unix.Flock(cfd, unix.LOCK_EX|unix.LOCK_NB) != nil {
					unix.Close(cfd)
					continue
				}
				note(c.dir(cfd, child, false, depth-1, false, atime, mtime))
				unix.Close(cfd)
			}
			if keepLevel {
				continue
			}
			// The times from before its contents went: emptying it
			// does not make it new.
			if c.aged && !c.old(atime, btime, ctime, mtime, c.ageByDir) {
				continue
			}
			if dryWalk {
				wouldRemove(child, true)
				deleted = true
				continue
			}
			// What stayed below it keeps the directory too.
			if err := unix.Unlinkat(dfd, n, unix.AT_REMOVEDIR); err != nil {
				if err != unix.ENOENT && err != unix.ENOTEMPTY && err != unix.EEXIST {
					note(&os.PathError{Op: "remove", Path: child, Err: err})
				}
				if err == unix.ENOTEMPTY {
					continue
				}
			}
			deleted = true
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
		if keepLevel {
			continue
		}
		if c.aged && !c.old(atime, btime, ctime, mtime, c.ageByFile) {
			continue
		}
		if dryWalk {
			wouldRemove(child, false)
			deleted = true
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
		deleted = true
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
	return c.sockets[linePath(path)] // bound as /run/x, walked as /var/run/x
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
			m[linePath(rest)] = true
		}
	}
	if sc.Err() != nil {
		return nil
	}
	return m
}
