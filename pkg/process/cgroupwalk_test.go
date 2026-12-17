package process

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// cgroupTree makes a directory that looks like cgroup A with the cgroups
// paths below it, handing controllers down with nothing running.
func cgroupTree(t *testing.T, paths ...string) string {
	t.Helper()
	root := t.TempDir()
	withCgroupRoot(t, root)
	a := filepath.Join(root, "A")
	for _, p := range append([]string{""}, paths...) {
		if err := os.MkdirAll(filepath.Join(a, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for f, v := range map[string]string{"cgroup.events": "populated 0\n", "cgroup.subtree_control": "memory\n"} {
		if err := os.WriteFile(filepath.Join(a, f), []byte(v), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return a
}

func flat(n int) (paths []string) {
	for i := range n {
		paths = append(paths, "c"+strconv.Itoa(i))
	}
	return paths
}

// countEntries counts the directory entries read from cgroups.
func countEntries(t *testing.T) *int {
	n := new(int)
	old := readCgroupDir
	readCgroupDir = func(f *os.File, max int) ([]os.DirEntry, error) {
		e, err := old(f, max)
		*n += len(e)
		return e, err
	}
	t.Cleanup(func() { readCgroupDir = old })
	return n
}

// What is below a delegated cgroup is its user's. A start that had to take
// the controllers out of all of it held every other one meanwhile. Now it
// gives up, for this service alone, and nothing is forked.
func TestReleaseControllersGivesUp(t *testing.T) {
	for name, c := range map[string]struct {
		paths []string
		ok    bool
	}{
		"as many as allowed": {flat(maxReleaseCgroups - 1), true},
		"too many":           {flat(maxReleaseCgroups), false},
		"very many":          {flat(5000), false},
		"deep":               {[]string{strings.Repeat("d/", maxReleaseDepth)}, true},
		"too deep":           {[]string{strings.Repeat("d/", maxReleaseDepth+1)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			a := cgroupTree(t, c.paths...)
			read := countEntries(t)
			forked := false
			beforeFork = func() { forked = true }
			defer func() { beforeFork = nil }()
			var warned []string
			_, ch, err := StartProcess(ExecParams{Command: []string{"/bin/true"}, CgroupPath: a,
				Warn: func(m string) { warned = append(warned, m) }})
			if ch != nil {
				<-ch
			}
			released := strings.Contains(strings.Join(warned, " "), "took the controllers out")
			if *read > maxReleaseCgroups+2*cgroupPiece+2 {
				t.Errorf("%d directory entries read", *read)
			}
			b, _ := os.ReadFile(filepath.Join(a, "cgroup.subtree_control"))
			if c.ok {
				// A plain directory takes no process: the fork fails.
				if !released || !forked {
					t.Errorf("not released (%q) or not forked (%v): %v", warned, forked, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "more than "+strconv.Itoa(maxReleaseCgroups)+" cgroups below it") {
				t.Errorf("the start's error is %v", err)
			}
			if released || forked || string(b) != "memory\n" {
				t.Errorf("after giving up: released %v, forked %v, subtree_control %q", released, forked, b)
			}
		})
	}
}

// A stop removes a delegated tree up to a number of cgroups with the
// scheduling lock held, and RemoveWholeCgroupTree the rest.
func TestRemoveCgroupTreeInPieces(t *testing.T) {
	a := cgroupTree(t, flat(3*maxRemoveCgroups)...)
	for _, f := range []string{"cgroup.events", "cgroup.subtree_control"} {
		if err := os.Remove(filepath.Join(a, f)); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	old := rmdirCgroup
	rmdirCgroup = func(p string) error { n++; return old(p) }
	defer func() { rmdirCgroup = old }()
	if err := RemoveCgroupTree(a); !errors.Is(err, ErrCgroupsLeft) || n > maxRemoveCgroups+10 {
		t.Errorf("RemoveCgroupTree: %v after %d rmdir calls", err, n)
	}
	if err := RemoveWholeCgroupTree(a, 0); !errors.Is(err, ErrCgroupsLeft) {
		t.Errorf("RemoveWholeCgroupTree with no time: %v", err)
	}
	if err := RemoveWholeCgroupTree(a, time.Minute); err != nil {
		t.Errorf("RemoveWholeCgroupTree: %v", err)
	}
	if _, err := os.Stat(a); !os.IsNotExist(err) {
		t.Errorf("still there: %v", err)
	}
}

// The ones that stay (a file in them, as a process in a cgroup) do not
// keep the others from being removed.
func TestRemoveCgroupTreePastBusyOnes(t *testing.T) {
	a := cgroupTree(t, flat(500)...)
	for i := range 300 {
		if err := os.WriteFile(filepath.Join(a, "c"+strconv.Itoa(i), "busy"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := RemoveWholeCgroupTree(a, time.Minute); err == nil {
		t.Error("removed")
	}
	left, _ := filepath.Glob(filepath.Join(a, "c*[0-9]"))
	if len(left) != 300 {
		t.Errorf("%d cgroups left, want the 300 that cannot go", len(left))
	}
}

func TestKillCgroupWalkIsBounded(t *testing.T) {
	a := cgroupTree(t, flat(maxSignalCgroups+2000)...)
	if err := os.WriteFile(filepath.Join(a, "cgroup.procs"), []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o644); err != nil {
		t.Fatal(err)
	}
	read := countEntries(t)
	err := KillCgroup(a, syscall.Signal(0))
	if err == nil || !strings.Contains(err.Error(), "were not signalled") {
		t.Errorf("error %v", err)
	}
	if *read > maxSignalCgroups+2*cgroupPiece {
		t.Errorf("%d directory entries read", *read)
	}
}

// The writes cost more than the look: 255 cgroups with one below each and
// three controllers took seconds, one controller at a time.
func TestReleaseControllersWrites(t *testing.T) {
	var paths []string
	for i := range 255 {
		paths = append(paths, fmt.Sprintf("c%d/l", i))
	}
	for name, c := range map[string]struct {
		refuse func(s string) bool
		max    int
	}{
		"at once":         {func(string) bool { return false }, 256},
		"refused":         {func(string) bool { return true }, 256 + maxReleaseSingle},
		"refused at once": {func(s string) bool { return strings.Contains(s, " ") }, 256 + maxReleaseSingle},
	} {
		t.Run(name, func(t *testing.T) {
			a := cgroupTree(t, paths...)
			for _, p := range append([]string{"top"}, paths...) {
				d := filepath.Dir(filepath.Join(a, p))
				if err := os.WriteFile(filepath.Join(d, "cgroup.subtree_control"), []byte("cpu memory pids\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			n, last := 0, ""
			old := writeSubtreeControl
			writeSubtreeControl = func(dir, s string) error {
				n++
				last = dir + " " + s
				if c.refuse(s) {
					return syscall.EBUSY
				}
				return nil
			}
			defer func() { writeSubtreeControl = old }()
			var warned string
			if err := releaseControllers(a, func(m string) { warned = m }); err != nil {
				t.Fatal(err)
			}
			if n != c.max {
				t.Errorf("%d writes, want %d", n, c.max)
			}
			if name == "at once" && (last != a+" -cpu -memory -pids" || !strings.Contains(warned, a+" (cpu memory pids), ")) {
				t.Errorf("last write %q, warned %q", last, warned)
			}
		})
	}
}

// The kernel waits once for each level that hands controllers down.
func TestReleaseControllersLevels(t *testing.T) {
	for levels := maxReleaseLevels; levels <= maxReleaseLevels+1; levels++ {
		a := cgroupTree(t, strings.Repeat("d/", levels))
		d := a
		for range levels {
			if err := os.WriteFile(filepath.Join(d, "cgroup.subtree_control"), []byte("memory\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			d = filepath.Join(d, "d")
		}
		n := 0
		old := writeSubtreeControl
		writeSubtreeControl = func(dir, s string) error { n++; return nil }
		err := releaseControllers(a, nil)
		writeSubtreeControl = old
		if want := levels <= maxReleaseLevels; (err == nil) != want || want != (n == levels) || !want && n != 0 {
			t.Errorf("%d levels: %d writes, %v", levels, n, err)
		}
	}
}
