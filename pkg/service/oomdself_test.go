package service

import (
	"os"
	"path/filepath"
	"testing"
)

// cgroup.kill spares nobody: it is not written for a cgroup slinit is in.
func TestWriteCgroupKillSparesSelf(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "cgroup.kill")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	old := cgroupHoldsSelf
	t.Cleanup(func() { cgroupHoldsSelf = old })
	for _, held := range []bool{true, false} {
		cgroupHoldsSelf = func(p string) bool { return held && p == dir }
		err := writeCgroupKill(dir)
		if b, _ := os.ReadFile(file); (err != nil) != held || (len(b) == 0) != held {
			t.Errorf("slinit in it %v: error %v, wrote %q", held, err, b)
		}
	}
}
