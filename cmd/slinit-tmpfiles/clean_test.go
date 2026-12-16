package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

func TestParseAge(t *testing.T) {
	cases := []struct {
		raw, kind string
		ok        bool
		age       time.Duration
		keep      bool
		f, d      ageBy
		inf       bool
	}{
		{"10d", "d", true, 240 * time.Hour, false, ageByDefaultFile, ageByDefaultDir, false},
		{"~1h", "d", true, time.Hour, true, ageByDefaultFile, ageByDefaultDir, false},
		{"am:5m", "d", true, 5 * time.Minute, false, ageByA | ageByM, ageByDefaultDir, false},
		{"AB:1w", "d", true, 7 * 24 * time.Hour, false, ageByDefaultFile, ageByA | ageByB, false},
		{"m M:30", "d", true, 30 * time.Second, false, ageByM, ageByM, false},
		{"~cM:1h", "D", true, time.Hour, true, ageByC, ageByM, false},
		{"infinity", "d", true, 0, false, ageByDefaultFile, ageByDefaultDir, true},
		{"x:1d", "d", false, 0, false, 0, 0, false},
		{":1d", "d", false, 0, false, 0, 0, false},
		{"~5", "r", false, 0, false, 0, 0, false},
		{"soon", "d", false, 0, false, 0, 0, false},
	}
	for _, c := range cases {
		sp, err := parseAge(c.raw, c.kind)
		if (err == nil) != c.ok {
			t.Errorf("%q: err %v", c.raw, err)
			continue
		}
		if !c.ok {
			continue
		}
		if sp.age != c.age || sp.keepFirst != c.keep || sp.ageByFile != c.f || sp.ageByDir != c.d || sp.infinite != c.inf {
			t.Errorf("%q: %+v", c.raw, sp)
		}
	}
	// systemd's values, written out: a and A are atime, then b, c, m.
	if ageByDefaultFile != ageByA|ageByB|ageByC|ageByM || ageByDefaultDir != ageByA|ageByB|ageByM {
		t.Error("defaults differ from systemd's AGE_BY_DEFAULT_FILE/DIR")
	}
}

func TestForPassClean(t *testing.T) {
	for _, k := range []string{"d", "D", "v", "q", "Q", "C", "e", "x", "X"} {
		if e, ok := forPass(entry{kind: k, age: "1d"}, passClean); !ok || !e.cleanPass {
			t.Errorf("%s with an age: not cleaned", k)
		}
		if _, ok := forPass(entry{kind: k}, passClean); ok {
			t.Errorf("%s without an age: cleaned", k)
		}
	}
	for _, k := range []string{"f", "r", "R", "L", "z", "w"} {
		if _, ok := forPass(entry{kind: k, age: "1d"}, passClean); ok {
			t.Errorf("%s with an age: cleaned", k)
		}
	}
	if got := passes(true, true, true, false); len(got) != 3 || got[0] != passRemove || got[1] != passClean || got[2] != passCreate {
		t.Errorf("passes: %v", got)
	}
}

// withNow moves the clock --clean measures against: a file made now has
// a ctime and btime of now that no test can set back, so the cutoff
// moves instead.
func withNow(t *testing.T, n time.Time) {
	t.Helper()
	saved := now
	now = func() time.Time { return n }
	t.Cleanup(func() { now = saved })
}

func mk(t *testing.T, p string, mtime time.Time) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestCleanRemovesWhatIsOld(t *testing.T) {
	base := time.Now()
	future := base.Add(48 * time.Hour)
	withNow(t, future)
	d := filepath.Join(t.TempDir(), "d")
	mk(t, filepath.Join(d, "old"), base)
	mk(t, filepath.Join(d, "new"), future.Add(-time.Hour))
	mk(t, filepath.Join(d, "olddir", "f"), base)
	mk(t, filepath.Join(d, "newdir", "f"), base)
	os.Chtimes(filepath.Join(d, "olddir"), base, base)
	os.Chtimes(filepath.Join(d, "newdir"), future.Add(-time.Hour), future.Add(-time.Hour))
	dirTime := base.Add(-72 * time.Hour).Truncate(time.Second)
	os.Chtimes(d, dirTime, dirTime)

	e, ok := forPass(entry{kind: "d", path: d, age: "1d"}, passClean)
	if !ok {
		t.Fatal("not in the clean pass")
	}
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(d, "old")) || exists(filepath.Join(d, "olddir")) {
		t.Error("what is older than the age stayed")
	}
	if !exists(filepath.Join(d, "new")) {
		t.Error("a new file went")
	}
	// newdir is new itself, its file is old: the file goes, the
	// directory stays.
	if exists(filepath.Join(d, "newdir", "f")) || !exists(filepath.Join(d, "newdir")) {
		t.Error("newdir: the old file should go and the new directory stay")
	}
	st, err := os.Stat(d)
	if err != nil {
		t.Fatalf("the directory itself went: %v", err)
	}
	if !st.ModTime().Equal(dirTime) {
		t.Errorf("the directory's mtime was not put back: %v, want %v", st.ModTime(), dirTime)
	}
}

func TestCleanKeepsTheFirstLevel(t *testing.T) {
	base := time.Now()
	withNow(t, base.Add(48*time.Hour))
	d := filepath.Join(t.TempDir(), "d")
	mk(t, filepath.Join(d, "top"), base)
	mk(t, filepath.Join(d, "sub", "deep"), base)
	os.Chtimes(filepath.Join(d, "sub"), base, base)
	e, _ := forPass(entry{kind: "d", path: d, age: "~1d"}, passClean)
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(d, "top")) || !exists(filepath.Join(d, "sub")) {
		t.Error("~ did not keep the first level")
	}
	if exists(filepath.Join(d, "sub", "deep")) {
		t.Error("~ kept the second level too")
	}
}

// age-by narrows the times looked at: a file read recently but not
// written for long goes with m:, and stays by default (its atime).
func TestCleanAgeBy(t *testing.T) {
	base := time.Now()
	future := base.Add(48 * time.Hour)
	withNow(t, future)
	d := filepath.Join(t.TempDir(), "d")
	f := filepath.Join(d, "f")
	mk(t, f, base)
	os.Chtimes(f, future.Add(-time.Hour), base) // atime new, mtime old
	e, _ := forPass(entry{kind: "d", path: d, age: "1d"}, passClean)
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if !exists(f) {
		t.Fatal("by default a recent atime keeps the file")
	}
	e, _ = forPass(entry{kind: "d", path: d, age: "m:1d"}, passClean)
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if exists(f) {
		t.Error("m: kept a file whose mtime is old")
	}
}

// What --remove's walk keeps, --clean keeps however old it is: another
// line's path, a sticky file.
func TestCleanKeepsWhatTheWalkKeeps(t *testing.T) {
	base := time.Now()
	withNow(t, base.Add(48*time.Hour))
	d := filepath.Join(t.TempDir(), "d")
	mk(t, filepath.Join(d, "named"), base)
	mk(t, filepath.Join(d, "sticky"), base)
	os.Chmod(filepath.Join(d, "sticky"), 0o644|os.ModeSticky)
	os.Chtimes(filepath.Join(d, "sticky"), base, base)
	all := []entry{{kind: "d", path: d, age: "1d"}, {kind: "x", path: filepath.Join(d, "nam*")}}
	e, _ := forPass(all[0], passClean)
	e.keep = otherLines(all)
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(d, "named")) || !exists(filepath.Join(d, "sticky")) {
		t.Error("the x path or the sticky file went")
	}
}

// Nothing to clean: a missing path, a file, an infinite or unreadable
// age.
func TestCleanEdges(t *testing.T) {
	base := time.Now()
	withNow(t, base.Add(48*time.Hour))
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	mk(t, file, base)
	for _, p := range []string{filepath.Join(dir, "missing"), file} {
		e, _ := forPass(entry{kind: "d", path: p, age: "1d"}, passClean)
		if err := apply(e); err != nil {
			t.Errorf("%s: %v", p, err)
		}
	}
	keep := filepath.Join(dir, "inf", "f")
	mk(t, keep, base)
	e, _ := forPass(entry{kind: "d", path: filepath.Dir(keep), age: "infinity"}, passClean)
	if err := apply(e); err != nil || !exists(keep) {
		t.Errorf("infinity: %v, kept %v", err, exists(keep))
	}
	e, _ = forPass(entry{kind: "d", path: filepath.Dir(keep), age: "soon"}, passClean)
	if err := apply(e); err == nil || !exists(keep) {
		t.Errorf("a bad age: %v, kept %v", err, exists(keep))
	}
}

// A symlink at a line's path is never followed, literal or matched by a
// glob, and is no failure; here the test's user owns it.
func TestCleanNeverFollowsALink(t *testing.T) {
	cleanALink(t)
}

// The same with root's links, which were followed before.
func TestCleanNeverFollowsRootsLink(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if nstest.Inside() {
		enterJail(t) // the host's /tmp is not root's in here
	}
	cleanALink(t)
}

func cleanALink(t *testing.T) {
	t.Helper()
	base := time.Now()
	withNow(t, base.Add(48*time.Hour))
	for _, pat := range []string{"cur", "cu*", "cur/"} {
		dir := t.TempDir()
		mk(t, filepath.Join(dir, "data", "precious"), base)
		mk(t, filepath.Join(dir, "srv", "cut", "old"), base)
		if err := os.Symlink(filepath.Join(dir, "data"), filepath.Join(dir, "srv", "cur")); err != nil {
			t.Fatal(err)
		}
		e, _ := forPass(entry{kind: "e", path: filepath.Join(dir, "srv") + "/" + pat, age: "1d"}, passClean)
		if err := apply(e); err != nil {
			t.Errorf("%s: %v", pat, err)
		}
		if !exists(filepath.Join(dir, "data", "precious")) {
			t.Errorf("%s: cleaning followed a symlink", pat)
		}
		if pat == "cu*" && exists(filepath.Join(dir, "srv", "cut", "old")) {
			t.Errorf("%s: the directory beside the link was not cleaned", pat)
		}
	}
}

// A C line cleans what it copied; without its source it copied nothing,
// and the directory at its path is someone else's.
func TestCleanCopyNeedsItsSource(t *testing.T) {
	base := time.Now()
	withNow(t, base.Add(48*time.Hour))
	for _, source := range []bool{true, false} {
		dir := t.TempDir()
		mk(t, filepath.Join(dir, "copy", "old"), base)
		if source {
			os.Mkdir(filepath.Join(dir, "src"), 0o755)
		}
		e, _ := forPass(entry{kind: "C", path: filepath.Join(dir, "copy"), arg: filepath.Join(dir, "src"), age: "1d"}, passClean)
		if err := apply(e); isSkip(err) == source || source && err != nil {
			t.Errorf("source there %v: %v", source, err)
		}
		if exists(filepath.Join(dir, "copy", "old")) == source {
			t.Errorf("source there %v: the old file should go only then", source)
		}
	}
}

// --dry-run walks as the real run does, prints what would go, and
// removes nothing.
func TestCleanDryRunRemovesNothing(t *testing.T) {
	base := time.Now()
	withNow(t, base.Add(48*time.Hour))
	d := filepath.Join(t.TempDir(), "d")
	mk(t, filepath.Join(d, "old"), base)
	mk(t, filepath.Join(d, "olddir", "f"), base)
	os.Chtimes(filepath.Join(d, "olddir"), base, base)
	dryWalk = true
	t.Cleanup(func() { dryWalk = false })
	for _, e := range []entry{
		{kind: "d", path: d, age: "1d"},
		{kind: "D", path: d},
		{kind: "R", path: d},
	} {
		p := passClean
		if e.age == "" {
			p = passRemove
		}
		e, _ = forPass(e, p)
		if err := apply(e); err != nil {
			t.Fatalf("%s: %v", e.kind, err)
		}
	}
	for _, p := range []string{"old", "olddir/f", "olddir", "."} {
		if !exists(filepath.Join(d, p)) {
			t.Errorf("the dry run removed %s", p)
		}
	}
}
