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
