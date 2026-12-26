package safepath

import (
	"math/rand/v2"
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
// under the same lock.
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

// SoleName reports whether name in dirfd is, at one moment during the
// call, the one and only name of the inode st describes, not a directory.
//
// The link count of an open descriptor does not say that: the name it was
// opened by may be gone by then, and the one that is left be a file
// elsewhere. Nor does looking the name up again. Names come and go between
// two looks, and one look can find a name that is no longer counted: the
// kernel takes a removed name, or one another file is renamed over, off the
// inode first, and only then out of what a lookup finds.
//
// So it takes two looks, with settleDir between them, that see one link and
// the same ctime, one older than the first look. A removal the first look
// saw half of is complete by the second, which then finds no such name; and
// for the name to be back, or for any other change of the names since the
// first look began, the ctime would be a later one. (Making a name has no
// such half: the link is counted before the name can be found.) A file
// changed too recently to tell is looked at again a little later. A ctime
// ahead of the clock, as at boot before the clock is set, is as good as an
// old one: a change made now would not leave it.
func SoleName(dirfd int, name string, st *unix.Stat_t) bool {
	const step = 5 * time.Millisecond
	for waited := time.Duration(0); ; waited += step {
		var from, to unix.Timespec
		var cur, again unix.Stat_t
		// The kernel sets a ctime by the coarse clock, or a later one.
		if soleNameClock(unix.CLOCK_REALTIME_COARSE, &from) != nil ||
			!isSoleName(dirfd, name, st, &cur) ||
			soleNameClock(unix.CLOCK_REALTIME, &to) != nil {
			return false
		}
		if notSetBetween(cur.Ctim, from, to) {
			if soleNameSettle(dirfd) != nil || !isSoleName(dirfd, name, st, &again) {
				return false
			}
			if again.Ctim == cur.Ctim {
				return true
			}
		}
		if HardlinksProtected() {
			return true // no such name can have been a user's: do not wait
		}
		if waited >= soleNameWait || !soleNameMayWait(step) {
			return false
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

// soleNameLooks is how often soleNameAtOnce looks again at a file whose ctime
// does not settle it.
const soleNameLooks = 32

// soleNameAtOnce is SoleName for a caller that must not wait, such as PID 1
// opening a log-file. A ctime older than the first look settles it as there.
// A log written to until a moment ago has a newer one, and refusing it would
// keep the service from starting. Its name is looked up several times then,
// with settleDir before each: a name that is not the file's one name would
// have to be back, and half removed again, at every single look. That is not
// proof, as the ctime is, but close to it, in some 200 microseconds. The looks
// come at random moments, not in step with whoever changes the names.
func soleNameAtOnce(dirfd int, name string, st *unix.Stat_t) bool {
	var from, to unix.Timespec
	var first, again unix.Stat_t
	if soleNameClock(unix.CLOCK_REALTIME_COARSE, &from) != nil ||
		!isSoleName(dirfd, name, st, &first) ||
		soleNameClock(unix.CLOCK_REALTIME, &to) != nil {
		return false
	}
	old := notSetBetween(first.Ctim, from, to)
	for i := 0; i < soleNameLooks; i++ {
		if soleNameSettle(dirfd) != nil || !isSoleName(dirfd, name, st, &again) {
			return false
		}
		if old && again.Ctim == first.Ctim {
			return true
		}
		for end := time.Now().Add(rand.N(8 * time.Microsecond)); time.Now().Before(end); {
		}
	}
	return true
}
