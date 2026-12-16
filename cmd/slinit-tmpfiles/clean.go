package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/pkg/config"
	"golang.org/x/sys/unix"
)

// --clean, systemd-tmpfiles' age-based cleanup: below the directory of a
// d, D, v, q, Q, C, e, x or X line with an Age, what is older than the
// Age goes, by the walk --remove uses (remove.go) and with its rules for
// what stays. Not taken: r and R with an Age (systemd 258's removal of
// the path itself once it is old), and the Age an X line without one
// inherits from the directory line above it; both leave their paths.

// ageBy is the set of times an entry must be older than the cutoff by.
type ageBy uint8

const (
	ageByA ageBy = 1 << iota // atime
	ageByB                   // btime (creation)
	ageByC                   // ctime
	ageByM                   // mtime
)

// systemd's AGE_BY_DEFAULT_FILE and AGE_BY_DEFAULT_DIR: a directory's
// ctime is not looked at by default, since removing what is in it
// changes it.
const (
	ageByDefaultFile = ageByA | ageByB | ageByC | ageByM
	ageByDefaultDir  = ageByA | ageByB | ageByM
)

// ageSpec is a parsed Age column.
type ageSpec struct {
	age                 time.Duration
	infinite            bool
	keepFirst           bool // ~: what is directly in the directory stays
	ageByFile, ageByDir ageBy
}

// parseAge reads an Age as systemd does: [~][age-by:]timespan, age-by
// being letters of abcm (files) and ABCM (directories), whitespace
// ignored.
func parseAge(raw, kind string) (ageSpec, error) {
	sp := ageSpec{ageByFile: ageByDefaultFile, ageByDir: ageByDefaultDir}
	a := raw
	if strings.HasPrefix(a, "~") {
		if kind == "r" {
			return sp, fmt.Errorf("age modifier '~' is not supported for r lines")
		}
		sp.keepFirst = true
		a = a[1:]
	}
	if by, secs, ok := strings.Cut(a, ":"); ok {
		var f, d ageBy
		for _, ch := range by {
			switch ch {
			case ' ', '\t', '\n', '\r':
			case 'a':
				f |= ageByA
			case 'b':
				f |= ageByB
			case 'c':
				f |= ageByC
			case 'm':
				f |= ageByM
			case 'A':
				d |= ageByA
			case 'B':
				d |= ageByB
			case 'C':
				d |= ageByC
			case 'M':
				d |= ageByM
			default:
				return sp, fmt.Errorf("invalid age-by %q", by)
			}
		}
		if f == 0 && d == 0 {
			return sp, fmt.Errorf("invalid age-by %q", by)
		}
		if f != 0 {
			sp.ageByFile = f
		}
		if d != 0 {
			sp.ageByDir = d
		}
		a = secs
	}
	if strings.TrimSpace(a) == "infinity" {
		sp.infinite = true
		return sp, nil
	}
	d, ok := config.SystemdTimespan(a)
	if !ok {
		return sp, fmt.Errorf("invalid age %q", a)
	}
	sp.age = d
	return sp, nil
}

// old is systemd's needs_cleanup: an entry goes only when every time by
// names is older than the cutoff (a time the file system does not give
// does not hold it back).
func (c *cleanup) old(atime, btime, ctime, mtime int64, by ageBy) bool {
	for _, t := range []struct {
		bit ageBy
		v   int64
	}{{ageByM, mtime}, {ageByA, atime}, {ageByC, ctime}, {ageByB, btime}} {
		if by&t.bit != 0 && t.v != noTime && t.v >= c.cutoff {
			return false
		}
	}
	return true
}

// now is the clock --clean measures ages against; tests set it.
var now = time.Now

// cleanDir is one line in --clean's pass. A missing path, or one that
// is not a directory, is nothing to do, as systemd's opendir_and_stat
// finds. The directory itself is never removed.
func cleanDir(e entry) error {
	sp, err := parseAge(e.age, e.kind)
	if err != nil {
		return err
	}
	if sp.infinite {
		return nil
	}
	n := now()
	if sp.age > time.Duration(n.UnixNano()) {
		return nil // older than the epoch: nothing can be (systemd's n < age)
	}
	if e.emptySpec {
		return errEmptySpec // a whole parent would be cleaned (refusesRemoval)
	}
	if err := missingSource(e); err != nil {
		return err
	}
	cutoff := n.Add(-sp.age)
	pfd, name, err := safepath.OpenParent(e.path)
	if os.IsNotExist(err) || errors.Is(err, unix.ENOTDIR) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(pfd)
	fd, err := openCleanDir(pfd, name)
	if err != nil {
		if err == unix.ENOENT || err == unix.ENOTDIR {
			return nil
		}
		if err == errLinkedDir {
			// Not a failure, as in systemd, so that a link a user puts
			// where a glob matches does not fail every run; said, since
			// what it names was cleaned before 4.21.0. Printed here, not
			// returned: a glob may match several.
			fmt.Fprintf(os.Stderr, "slinit-tmpfiles: %s %s: a symbolic link; what it names is not cleaned\n", e.kind, e.path)
			return nil
		}
		return &os.PathError{Op: "open", Path: e.path, Err: err}
	}
	defer unix.Close(fd)
	var sx unix.Statx_t
	if err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_TYPE|unix.STATX_ATIME|unix.STATX_MTIME, &sx); err != nil {
		return &os.PathError{Op: "stat", Path: e.path, Err: err}
	}
	c := newCleanup(e.keep)
	c.aged = true
	c.cutoff = cutoff.UnixNano()
	c.ageByFile, c.ageByDir = sp.ageByFile, sp.ageByDir
	return c.dir(fd, filepath.Clean(e.path), isMountRoot(&sx), maxDepth, sp.keepFirst,
		statxNsec(&sx, unix.STATX_ATIME, sx.Atime), statxNsec(&sx, unix.STATX_MTIME, sx.Mtime))
}

// openCleanDir opens the directory name in pfd without updating its
// access time. A symlink there is never followed, whoever owns it, as
// systemd's opendir_nomod does not (errLinkedDir): the exclusions name
// paths, and below a link nothing is at the path another line, or an x
// line, names it by. Until 4.21.0 root's links were followed, and
// e /srv/* with a link /srv/cur -> /data emptied /data.
func openCleanDir(pfd int, name string) (int, error) {
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(pfd, name, flags|unix.O_NOATIME, 0)
	if err == unix.EPERM {
		fd, err = unix.Openat(pfd, name, flags, 0)
	}
	if err == unix.ENOTDIR || err == unix.ELOOP {
		// O_DIRECTORY and O_NOFOLLOW give a link ENOTDIR, as a file.
		var st unix.Stat_t
		if unix.Fstatat(pfd, name, &st, unix.AT_SYMLINK_NOFOLLOW) == nil && st.Mode&unix.S_IFMT == unix.S_IFLNK {
			return -1, errLinkedDir
		}
	}
	return fd, err
}

var errLinkedDir = errors.New("a symbolic link")
