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

// A change of a cgroup's event file is told.
func TestCgroupFileChangesAreTold(t *testing.T) {
	uid := os.Getuid()
	dir := ""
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
	defer os.Remove(dir)
	freeze := filepath.Join(dir, "cgroup.freeze")
	if err := os.WriteFile(freeze, []byte("0"), 0); err != nil {
		t.Skipf("cgroup.freeze: %v", err)
	}
	w := watchCgroupFile(filepath.Join(dir, "cgroup.events"))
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
	if w := watchCgroupFile(filepath.Join(t.TempDir(), "memory.events")); w != nil {
		t.Error("a watch on no file")
	}
}
