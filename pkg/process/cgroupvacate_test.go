package process

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// "docker exec" starts a process in the container's top cgroup, and the next
// controller cannot be enabled there: it is moved out and the write tried
// again. When that does not help the reason is told, not only that
// memory.max could not be written.
func TestEnableVacatesTheTop(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cg := filepath.Join(root, "apps.slice", "web")
	if err := os.MkdirAll(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	inTop := 0
	old := writeSubtreeControl
	defer func() { writeSubtreeControl = old }()
	writeSubtreeControl = func(dir, s string) error {
		if dir == root && inTop > 0 {
			return syscall.EBUSY
		}
		if dir == filepath.Dir(cg) {
			writeText(t, filepath.Join(cg, "cgroup.controllers"), "memory")
		}
		return nil
	}
	vacated := 0
	l := CgroupLevels{Top: root, InSlice: true, Vacate: func() bool { vacated++; inTop--; return true }}
	inTop = 2 // another comes while the first is moved
	if refused := l.enable(cg, []string{"memory"}); len(refused) != 0 || vacated != 2 {
		t.Errorf("refused %v after %d moves", refused, vacated)
	}

	if err := os.Remove(filepath.Join(cg, "cgroup.controllers")); err != nil {
		t.Fatal(err)
	}
	// As the kernel, no file to write where the controller is missing.
	if err := os.Mkdir(filepath.Join(cg, "memory.max"), 0o755); err != nil {
		t.Fatal(err)
	}
	inTop, l.Vacate = 1, func() bool { return false }
	writeSubtreeControl = func(dir, s string) error {
		if dir == root {
			return syscall.EBUSY
		}
		return syscall.ENOENT
	}
	err := applyCgroupSettings(cg, []CgroupSetting{{File: "memory.max", Value: "32M"}}, l)
	if err == nil || !strings.Contains(err.Error(), "the memory controller could not be enabled") ||
		!strings.Contains(err.Error(), "busy") {
		t.Errorf("told %v", err)
	}
	var warned []string
	l.Warn = func(s string) { warned = append(warned, s) }
	if err := DelegateCgroup(cg, []string{"memory"}, -1, -1, l); err != nil || len(warned) != 1 || !strings.Contains(warned[0], "memory") {
		t.Errorf("delegate: %v, warned %q", err, warned)
	}
}
