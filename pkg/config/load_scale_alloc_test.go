package config

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// What a load of a tree of systemd units allocates for one unit does not
// grow with their number. It did: each unit had a table made of all the
// names in the unit directories, twice and more, so that 4000 units took
// 4.4 GiB. Every fourth unit has another name, and a timer and a socket of
// another name are for every fourth.
func TestLoadAllocatesInStepWithTheUnits(t *testing.T) {
	perUnit := func(n int) (bytes, allocs float64) {
		dir := t.TempDir()
		writeScaleTree(t, dir, n, true, false)
		for i := 0; i < n; i += 4 {
			link(t, fmt.Sprintf("s%d.service", i), filepath.Join(dir, fmt.Sprintf("other%d.service", i)))
			writeFile(t, filepath.Join(dir, fmt.Sprintf("t%d.timer", i)), fmt.Sprintf("[Timer]\nOnCalendar=daily\nUnit=s%d.service\n", i))
			writeFile(t, filepath.Join(dir, fmt.Sprintf("t%d.socket", i)), fmt.Sprintf("[Socket]\nListenStream=/run/x\nService=s%d.service\n", i))
		}
		ageDir(t, dir)
		var before, after runtime.MemStats
		dl, _ := scaleLoader(dir, true)
		runtime.ReadMemStats(&before)
		if _, err := dl.LoadService("boot"); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		return float64(after.TotalAlloc-before.TotalAlloc) / float64(n), float64(after.Mallocs-before.Mallocs) / float64(n)
	}
	perUnit(10) // what is made once for the process
	b1, a1 := perUnit(150)
	b4, a4 := perUnit(600)
	t.Logf("a unit of 150: %.0f bytes in %.0f allocations; of 600: %.0f in %.0f", b1, a1, b4, a4)
	if b4 > 1.25*b1 || a4 > 1.25*a1 {
		t.Errorf("a unit of 600 costs %.0f bytes in %.0f allocations, one of 150 %.0f in %.0f: the cost grows with the number of units",
			b4, a4, b1, a1)
	}
}

// The directory itself is listed once in a load, however many units are in
// it, when it was not changed just now.
func TestLoadListsTheUnitDirectoryOnce(t *testing.T) {
	dir := t.TempDir()
	writeScaleTree(t, dir, 50, true, false)
	read := readDropinDir
	t.Cleanup(func() { readDropinDir = read })
	listed := 0
	readDropinDir = func(d string) ([]os.DirEntry, error) {
		if d == dir {
			listed++
		}
		return read(d)
	}
	dl, _ := scaleLoader(dir, true)
	if _, err := dl.LoadService("boot"); err != nil {
		t.Fatal(err)
	}
	if listed != 1 {
		t.Errorf("the unit directory was listed %d times, want once", listed)
	}
}
