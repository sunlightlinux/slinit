package service

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A cgroup without the memory controller has no kills to look for.
func TestOOMPollWait(t *testing.T) {
	f := filepath.Join(t.TempDir(), "memory.events")
	if d := oomPollWait(f, time.Second); d != 10*time.Second {
		t.Errorf("no file: %v, want 10s", d)
	}
	writeMemoryEvents(t, f, 0, 0)
	if d := oomPollWait(f, time.Second); d != time.Second {
		t.Errorf("a file: %v, want 1s", d)
	}
}

// testCgroup is an empty cgroup, whose cgroup.events changes when 1 and 0 are
// written to freeze.
func testCgroup(t *testing.T) (dir, freeze string) {
	t.Helper()
	uid := os.Getuid()
	for _, base := range []string{"/sys/fs/cgroup", fmt.Sprintf("/sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service", uid, uid)} {
		d := filepath.Join(base, fmt.Sprintf("slinit-test-%d", os.Getpid()))
		if os.Mkdir(d, 0o755) == nil {
			dir = d
			break
		}
	}
	if dir == "" {
		t.Skip("no cgroup to make one in")
	}
	t.Cleanup(func() { os.Remove(dir) })
	freeze = filepath.Join(dir, "cgroup.freeze")
	if err := os.WriteFile(freeze, []byte("0"), 0); err != nil {
		t.Skipf("cgroup.freeze: %v", err)
	}
	return dir, freeze
}

// A change of a cgroup's event file is told.
func TestCgroupFileChangesAreTold(t *testing.T) {
	dir, freeze := testCgroup(t)
	w := watchCgroupFile(filepath.Join(dir, "cgroup.events"), 0)
	if w == nil {
		t.Fatal("not watched")
	}
	defer w.close()
	told := func(what string) (open bool) {
		t.Helper()
		select {
		case _, open = <-w.changes():
			return open
		case <-time.After(20 * time.Second):
			t.Fatalf("not told: %s", what)
			return false
		}
	}
	told("the first look")
	for i := range 20 {
		v := []byte{'1' - byte(i%2)}
		if err := os.WriteFile(freeze, v, 0); err != nil {
			t.Fatal(err)
		}
		if !told(fmt.Sprintf("change %d", i)) {
			t.Fatal("the watch ended")
		}
	}
	select {
	case <-w.changes():
		t.Error("told of a change there was not")
	default:
	}
	w.close()
	if told("the close") {
		t.Error("told of a change after the close")
	}
	if w := watchCgroupFile(filepath.Join(t.TempDir(), "memory.events"), 0); w != nil {
		t.Error("a watch on no file")
	}
}

// Changes one after the other do not wake slinit for each; the last one is
// told in the end, and a close does not wait.
func TestCgroupFileChangesAreSpaced(t *testing.T) {
	const gap = 300 * time.Millisecond
	dir, freeze := testCgroup(t)
	w := watchCgroupFile(filepath.Join(dir, "cgroup.events"), gap)
	if w == nil {
		t.Fatal("not watched")
	}
	defer w.close()
	<-w.changes() // the first look
	write := func(i int) {
		if err := os.WriteFile(freeze, []byte{'1' - byte(i%2)}, 0); err != nil {
			t.Fatal(err)
		}
	}
	told, begun, i := 0, time.Now(), 0
	for ; time.Since(begun) < 4*gap; i++ {
		write(i)
		select {
		case <-w.changes():
			told++
		case <-time.After(time.Millisecond):
		}
	}
	if most := int(time.Since(begun)/gap) + 1; told < 2 || told > most {
		t.Errorf("told %d times in %v, want 2 to %d", told, time.Since(begun), most)
	}
	write(i)
	<-w.changes() // or a time-out of the test

	long := watchCgroupFile(filepath.Join(dir, "cgroup.events"), time.Hour)
	<-long.changes()
	write(0)
	write(1)
	// The watch is in its gap after this change, or already was: on a busy
	// machine the last freeze above may only take effect once this watch is
	// open, and its report is then one with the first look.
	select {
	case <-long.changes():
	case <-time.After(2 * time.Second):
	}
	long.close()
	select {
	case <-long.changes():
	case <-time.After(20 * time.Second):
		t.Error("a close waits for the gap")
	}
}
