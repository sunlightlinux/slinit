package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A service whose cgroup slinit is in is not frozen: slinit would be too,
// and could not thaw it. The cgroup is a plain directory, and nothing runs.
func TestFreezeSparesSelf(t *testing.T) {
	set, _ := newTestSet()
	svc := NewInternalService(set, "web")
	set.AddService(svc)
	dir := t.TempDir()
	svc.Record().SetCgroupPath(dir)
	file := filepath.Join(dir, "cgroup.freeze")
	old := cgroupHoldsSelf
	t.Cleanup(func() { cgroupHoldsSelf = old })
	for _, held := range []bool{true, false} {
		if err := os.WriteFile(file, []byte("0"), 0o644); err != nil {
			t.Fatal(err)
		}
		cgroupHoldsSelf = func(p string) bool { return held && p == dir }
		err := svc.Record().Freeze()
		b, _ := os.ReadFile(file)
		if held && (err == nil || !strings.Contains(err.Error(), "slinit itself is in its cgroup") || string(b) != "0" || svc.Record().frozen.Load()) {
			t.Errorf("slinit in it: error %v, wrote %q, frozen %v", err, b, svc.Record().frozen.Load())
		}
		if !held && (err != nil || string(b) != "1") {
			t.Errorf("slinit elsewhere: error %v, wrote %q", err, b)
		}
	}
	// A thaw is never refused.
	cgroupHoldsSelf = func(string) bool { return true }
	if err := svc.Record().Thaw(); err != nil {
		t.Error(err)
	}
}
