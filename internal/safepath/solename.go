package safepath

import (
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
	soleNameStat  = unix.Fstatat
	soleNameSleep = time.Sleep
	soleNameNow   = time.Now
	soleNameClock = unix.ClockGettime
)

// SoleName reports whether name in dirfd is, at one moment during the
// call, the one and only name of the inode st describes, not a directory.
//
// The link count of an open descriptor does not say that: the name it was
// opened by may be gone by then, and the one that is left be a file
// elsewhere. Nor does looking the name up again, as names come and go
// between any two looks. But a change of the names sets the inode's ctime:
// with one that was not set while this looked, all it saw held at once. A
// file changed that recently is looked at again a little later. (A ctime
// ahead of the clock, as at boot before the clock is set, is as good as an
// old one.)
func SoleName(dirfd int, name string, st *unix.Stat_t) bool {
	const step = 5 * time.Millisecond
	for waited := time.Duration(0); ; waited += step {
		var from, to unix.Timespec
		var cur unix.Stat_t
		// The kernel sets a ctime by the coarse clock, or a later one.
		if soleNameClock(unix.CLOCK_REALTIME_COARSE, &from) != nil ||
			soleNameStat(dirfd, name, &cur, unix.AT_SYMLINK_NOFOLLOW) != nil ||
			soleNameClock(unix.CLOCK_REALTIME, &to) != nil {
			return false
		}
		if cur.Dev != st.Dev || cur.Ino != st.Ino || cur.Nlink != 1 {
			return false
		}
		ctime := unix.TimespecToNsec(cur.Ctim)
		// Less what a file system that keeps microseconds rounds off.
		begin := unix.TimespecToNsec(from) - int64(time.Microsecond)
		if cur.Ctim.Nsec == 0 { // the file system may keep whole seconds
			begin -= from.Nano() % int64(time.Second)
		}
		if ctime < begin || ctime > unix.TimespecToNsec(to) {
			return true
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
