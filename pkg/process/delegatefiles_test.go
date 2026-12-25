package process

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The user a cgroup is delegated to gets the files the kernel names in
// /sys/kernel/cgroup/delegate, as from systemd, and no limit.
func TestDelegateCgroupFiles(t *testing.T) {
	root := t.TempDir()
	oldRoot, oldChown := cgroupRoot, chownCgroupFile
	defer func() { cgroupRoot, chownCgroupFile = oldRoot, oldChown }()
	cgroupRoot = root
	var given []string
	chownCgroupFile = func(p string, uid, gid int) error {
		if uid != 1234 || gid != 1235 {
			t.Errorf("%s given to %d:%d", p, uid, gid)
		}
		if _, err := os.Stat(p); err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		given = append(given, rel)
		return nil
	}
	cg := filepath.Join(root, "svc")
	want := []string{"svc", "svc/cgroup.procs", "svc/cgroup.subtree_control", "svc/cgroup.threads"}
	for _, f := range []string{"cgroup.procs", "cgroup.subtree_control", "cgroup.threads", "memory.max", "pids.max"} {
		if err := os.MkdirAll(cg, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cg, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Without the memory controller its files are not there.
	if err := DelegateCgroup(cg, nil, 1234, 1235, CgroupLevels{}); err != nil || !slices.Equal(given, want) {
		t.Errorf("given %v (%v), want %v", given, err, want)
	}
	given, want = nil, append(want, "svc/memory.oom.group", "svc/memory.reclaim")
	for _, f := range want[4:] {
		if err := os.WriteFile(filepath.Join(root, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := DelegateCgroup(cg, nil, 1234, 1235, CgroupLevels{}); err != nil || !slices.Equal(given, want) {
		t.Errorf("with memory: given %v (%v), want %v", given, err, want)
	}
}
