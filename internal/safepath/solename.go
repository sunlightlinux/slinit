package safepath

import (
	"errors"
	"fmt"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// soleNameWait is how long SoleName waits for a file somebody goes on
// changing, soleNameBudget for all of them in a minute: a user must not hold
// up the boot with a tree of such files. A minute, as slinit-supervise-daemon
// makes a pidfile anew at each respawn for as long as it runs.
const (
	soleNameWait   = 2 * time.Second
	soleNameBudget = 5 * time.Second
)

// soleNameSpent is what the minute that began at since has used.
var soleNameSpent struct {
	sync.Mutex
	since time.Time
	d     time.Duration
}

// soleNameMayWait takes d from the budget, and reports whether it was there.
func soleNameMayWait(d time.Duration) bool {
	b := &soleNameSpent
	b.Lock()
	defer b.Unlock()
	if now := soleNameNow(); b.since.IsZero() || now.Sub(b.since) >= time.Minute {
		b.since, b.d = now, 0
	}
	if b.d+d > soleNameBudget {
		return false
	}
	b.d += d
	return true
}

// Variables for the tests.
var (
	soleNameStat   = unix.Fstatat
	soleNameSettle = settleDir
	soleNameSleep  = time.Sleep
	soleNameNow    = time.Now
	soleNameClock  = unix.ClockGettime
)

// settleDir returns once every change to the names in dirfd (O_PATH will
// do) that was under way when it was called is complete: the kernel makes,
// renames and removes names with the directory locked, and reads its entries
// under the same lock. It reads one batch of them, of a kilobyte; on overlayfs
// the first batch makes the kernel read the whole merged directory.
func settleDir(dirfd int) error {
	const flags = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC
	fd, err := unix.Openat(dirfd, ".", flags|unix.O_NOATIME, 0)
	if err == unix.EPERM { // another user's
		fd, err = unix.Openat(dirfd, ".", flags, 0)
	}
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var buf [1024]byte
	for {
		if _, err = unix.Getdents(fd, buf[:]); err != unix.EINTR {
			return err
		}
	}
}

// isSoleName looks name up in dirfd and reports whether it is there, the
// inode st describes, and that has one link; cur is what it saw.
func isSoleName(dirfd int, name string, st, cur *unix.Stat_t) bool {
	return soleNameStat(dirfd, name, cur, unix.AT_SYMLINK_NOFOLLOW) == nil &&
		cur.Dev == st.Dev && cur.Ino == st.Ino && cur.Nlink == 1
}

// SoleName returns nil if name in dirfd is, at one moment during the
// call, the one and only name of the inode st describes, not a directory.
//
// Checked are two looks at the name, with settleDir between them: both must
// find the inode, with one link and the same ctime, and that ctime must be
// older than the first look, or ahead of the clock. A file changed too
// recently to tell is looked at again a little later, within soleNameWait
// and soleNameBudget. The error says why it is not, or could not be told.
func SoleName(dirfd int, name string, st *unix.Stat_t) error {
	const step = 5 * time.Millisecond
	for waited := time.Duration(0); ; waited += step {
		var from, to unix.Timespec
		var cur, again unix.Stat_t
		// The kernel sets a ctime by the coarse clock, or a later one.
		if soleNameClock(unix.CLOCK_REALTIME_COARSE, &from) != nil ||
			!isSoleName(dirfd, name, st, &cur) ||
			soleNameClock(unix.CLOCK_REALTIME, &to) != nil {
			return errNamesChanged
		}
		if notSetBetween(cur.Ctim, from, to) {
			if err := soleNameSettle(dirfd); err != nil {
				return fmt.Errorf("reading its directory: %w", err)
			}
			if !isSoleName(dirfd, name, st, &again) {
				return errNamesChanged
			}
			if again.Ctim == cur.Ctim {
				return nil
			}
		}
		if HardlinksProtected() {
			return nil // no such name can have been a user's: do not wait
		}
		if waited >= soleNameWait || !soleNameMayWait(step) {
			return errKeptChanging
		}
		soleNameSleep(step)
	}
}

// notSetBetween reports whether ctime cannot be one the kernel set from
// from, by the coarse clock, to to.
func notSetBetween(ctime, from, to unix.Timespec) bool {
	// Less what a file system that keeps microseconds rounds off.
	begin := unix.TimespecToNsec(from) - int64(time.Microsecond)
	if ctime.Nsec == 0 { // the file system may keep whole seconds
		begin -= from.Nano() % int64(time.Second)
	}
	ns := unix.TimespecToNsec(ctime)
	return ns < begin || ns > unix.TimespecToNsec(to)
}

// Why a name was not found to be the file's one name.
var (
	errNamesChanged = errors.New("its names changed while it was looked at")
	errKeptChanging = errors.New("the file kept changing while it was opened")
)

// soleNameTries is how often soleNameAtOnce compares two looks.
const soleNameTries = 4

// soleNameAtOnce is SoleName for a caller that must not wait, such as PID 1
// opening a log-file: name must be there with one link and the same ctime
// before and after the directory was read, however recent that ctime is. Where
// only the ctime differs, as in a log that is written to, that is tried again,
// soleNameTries times in all. In a directory this process may not read, the
// first look has to do. The error is errNamesChanged, errKeptChanging or one
// of reading the directory.
func soleNameAtOnce(dirfd int, name string, st *unix.Stat_t) error {
	var last, cur unix.Stat_t
	if !isSoleName(dirfd, name, st, &last) {
		return errNamesChanged
	}
	for i := 0; i < soleNameTries; i++ {
		switch err := soleNameSettle(dirfd); err {
		case nil:
		case unix.EACCES, unix.EPERM:
			return nil
		default:
			return fmt.Errorf("reading its directory: %w", err)
		}
		if !isSoleName(dirfd, name, st, &cur) {
			return errNamesChanged
		}
		if cur.Ctim == last.Ctim {
			return nil
		}
		last = cur
	}
	return errKeptChanging
}
