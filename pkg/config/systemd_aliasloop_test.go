package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Two alias links naming each other used to redirect for ever: a stack
// overflow, which in PID 1 is a kernel panic. The loop is refused.
func TestSystemdAliasLoopIsRefused(t *testing.T) {
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	writeUnit(t, lib, "a.service", "[Service]\nExecStart=/bin/a\n")
	writeUnit(t, lib, "b.service", "[Service]\nExecStart=/bin/b\n")
	os.MkdirAll(etc, 0o755)
	os.Symlink(filepath.Join(lib, "b.service"), filepath.Join(etc, "a.service"))
	os.Symlink(filepath.Join(lib, "a.service"), filepath.Join(etc, "b.service"))

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{etc, lib})
	set.SetLoader(dl)
	_, err := dl.LoadService("a")
	if err == nil || !strings.Contains(err.Error(), "alias loop") {
		t.Fatalf("got %v, want an alias loop error", err)
	}
	// And the loader is usable afterwards.
	writeUnit(t, lib, "c.service", "[Service]\nExecStart=/bin/c\n")
	if _, err := dl.LoadService("c"); err != nil {
		t.Errorf("after the loop: %v", err)
	}
}
