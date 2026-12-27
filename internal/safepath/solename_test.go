package safepath

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func soleNameDir(t *testing.T) (dirfd int, dir string, st unix.Stat_t) {
	t.Helper()
	oldProtected := HardlinksProtected
	reset := func() { soleNameSpent.since, soleNameSpent.d = time.Time{}, 0 }
	reset()
	t.Cleanup(func() { HardlinksProtected = oldProtected; reset() })
	HardlinksProtected = func() bool { return false }
	dir = t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dirfd, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { unix.Close(dirfd) })
	if err := unix.Fstatat(dirfd, "f", &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		t.Fatal(err)
	}
	return dirfd, dir, st
}

func TestSoleName(t *testing.T) {
	dirfd, dir, st := soleNameDir(t)
	f, g := filepath.Join(dir, "f"), filepath.Join(dir, "g")
	// Made this moment, so it may take a second look.
	if SoleName(dirfd, "f", &st) != nil {
		t.Error("a file with one name")
	}
	if err := os.Link(f, g); err != nil {
		t.Skip(err)
	}
	if SoleName(dirfd, "f", &st) == nil {
		t.Error("true for a file with two names")
	}
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if SoleName(dirfd, "f", &st) == nil {
		t.Error("true for a name that is gone")
	}
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if SoleName(dirfd, "f", &st) == nil {
		t.Error("true for another file of that name")
	}
}

// Only a ctime that cannot be from while it looked settles it.
func TestSoleNameChangeTime(t *testing.T) {
	dirfd, _, st := soleNameDir(t)
	oldStat, oldSleep, oldClock, oldNow := soleNameStat, soleNameSleep, soleNameClock, soleNameNow
	t.Cleanup(func() {
		soleNameStat, soleNameSleep, soleNameClock, soleNameNow = oldStat, oldSleep, oldClock, oldNow
	})
	mono := time.Now()
	soleNameNow = func() time.Time { return mono }
	const now = int64(1_000_000_000_500_000_000)
	soleNameClock = func(int32, *unix.Timespec) error { return nil }
	for _, c := range []struct {
		name  string
		ctime int64
		want  bool
	}{
		{"older", now - int64(time.Millisecond), true},
		{"the same moment", now, false},
		{"rounded to the microsecond", now - 900, false},
		{"rounded to this second", now - now%int64(time.Second), false},
		{"rounded to the last second", now - now%int64(time.Second) - int64(time.Second), true},
		{"ahead of the clock", now + int64(time.Hour), true},
	} {
		mono = mono.Add(time.Minute) // a new budget
		var waited time.Duration
		soleNameSleep = func(d time.Duration) { waited += d }
		soleNameClock = func(_ int32, ts *unix.Timespec) error { *ts = unix.NsecToTimespec(now); return nil }
		soleNameStat = func(fd int, name string, cur *unix.Stat_t, flags int) error {
			*cur = st
			cur.Ctim = unix.NsecToTimespec(c.ctime)
			return nil
		}
		if got := SoleName(dirfd, "f", &st) == nil; got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
		if waited > soleNameWait || c.want && waited > 0 || !c.want && waited == 0 {
			t.Errorf("%s: waited %v", c.name, waited)
		}
	}

	// All files share a budget, a new one each minute, and there is nothing
	// to wait for where users cannot make such names.
	soleNameStat = func(fd int, name string, cur *unix.Stat_t, flags int) error {
		*cur = st
		cur.Ctim = unix.NsecToTimespec(now)
		return nil
	}
	waits := 0
	soleNameSleep = func(time.Duration) { waits++ }
	for minute := 0; minute < 2; minute++ {
		waits = 0
		mono = mono.Add(time.Minute)
		for i := 0; i < 4; i++ {
			if SoleName(dirfd, "f", &st) == nil {
				t.Fatal("true for a file that goes on changing")
			}
		}
		if want := int(soleNameBudget / (5 * time.Millisecond)); waits != want {
			t.Errorf("minute %d: waited %d times on a budget for %d", minute, waits, want)
		}
	}
	waits = 0
	HardlinksProtected = func() bool { return true }
	if SoleName(dirfd, "f", &st) != nil || waits != 0 {
		t.Errorf("fs.protected_hardlinks on: waited %d times", waits)
	}
}

// The kernel takes a removed name off the inode, and sets the ctime, before a
// lookup stops finding it. A remover that is held up in between leaves a name
// that is there, one link and a ctime as old as one likes; that ends once it
// is done, which reading the directory waits for.
func TestSoleNameHalfRemoved(t *testing.T) {
	oldStat, oldSettle, oldSleep := soleNameStat, soleNameSettle, soleNameSleep
	t.Cleanup(func() { soleNameStat, soleNameSettle, soleNameSleep = oldStat, oldSettle, oldSleep })
	soleNameSleep = func(time.Duration) {}
	for _, c := range []struct {
		name string
		// what the name shows once the removal is complete
		after func(st *unix.Stat_t) error
		want  bool
	}{
		{"removed", func(*unix.Stat_t) error { return unix.ENOENT }, false},
		{"replaced by another file", func(st *unix.Stat_t) error { st.Ino++; return nil }, false},
		{"back, with two links", func(st *unix.Stat_t) error { st.Nlink = 2; return nil }, false},
		{"back, and half removed again", func(st *unix.Stat_t) error {
			st.Ctim = unix.NsecToTimespec(time.Now().UnixNano())
			return nil
		}, false},
		{"nothing was removed", func(*unix.Stat_t) error { return nil }, true},
	} {
		dirfd, _, st := soleNameDir(t)
		st.Ctim.Sec -= 100
		settled := false
		soleNameSettle = func(fd int) error {
			settled = true
			return oldSettle(fd)
		}
		soleNameStat = func(fd int, name string, cur *unix.Stat_t, flags int) error {
			*cur = st
			if settled {
				return c.after(cur)
			}
			return nil
		}
		if got := SoleName(dirfd, "f", &st) == nil; got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}

	// It is the directory given that is read, and one that cannot be read
	// settles nothing.
	soleNameStat, soleNameSettle = oldStat, oldSettle
	dirfd, dir, _ := soleNameDir(t)
	if err := settleDir(dirfd); err != nil {
		t.Error("settleDir:", err)
	}
	if err := os.Remove(filepath.Join(dir, "f")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := settleDir(dirfd); err == nil {
		t.Error("settleDir read a directory that is gone")
	}
}

// soleNameAtOnce takes two looks with the directory read once in between, never
// waits, and goes by the same rule whether the file is old or just changed.
func TestSoleNameAtOnce(t *testing.T) {
	oldStat, oldSettle, oldSleep := soleNameStat, soleNameSettle, soleNameSleep
	t.Cleanup(func() { soleNameStat, soleNameSettle, soleNameSleep = oldStat, oldSettle, oldSleep })
	dirfd, _, st := soleNameDir(t)
	soleNameSleep = func(time.Duration) { t.Error("waited") }
	same := func(*unix.Stat_t) error { return nil }
	gone := func(*unix.Stat_t) error { return unix.ENOENT }
	for _, c := range []struct {
		name          string
		first, second func(*unix.Stat_t) error
		want          bool
		settles       int
	}{
		{"nothing changed", same, same, true, 1},
		{"gone at the first look", gone, same, false, 0},
		{"gone at the second", same, gone, false, 1},
		{"two links at the second", same, func(st *unix.Stat_t) error { st.Nlink = 2; return nil }, false, 1},
		{"another file at the second", same, func(st *unix.Stat_t) error { st.Ino++; return nil }, false, 1},
		{"another change time at the second", same, func(st *unix.Stat_t) error { st.Ctim.Nsec ^= 1; return nil }, true, 2},
	} {
		for _, age := range []time.Duration{0, time.Hour} {
			ctime := unix.NsecToTimespec(time.Now().Add(-age).UnixNano())
			looks, settles := 0, 0
			soleNameSettle = func(fd int) error { settles++; return oldSettle(fd) }
			soleNameStat = func(fd int, name string, cur *unix.Stat_t, flags int) error {
				*cur = st
				cur.Ctim = ctime
				looks++
				if settles == 0 {
					return c.first(cur)
				}
				return c.second(cur)
			}
			if err := soleNameAtOnce(dirfd, "f", &st); (err == nil) != c.want || settles != c.settles || looks != settles+1 {
				t.Errorf("%s, changed %v ago: %v after %d looks and %d reads of the directory, want %v after %d reads (%v)",
					c.name, age, err == nil, looks, settles, c.want, c.settles, err)
			}
		}
	}
}
