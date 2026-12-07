package pathwatch

import (
	"os"
	"path/filepath"
	"testing"
)

// A symlink a service's user planted on a start-on-path-make-directory
// path does not have root make directories in its target.
func TestMakeDirectoriesRefusesPlantedLink(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root every file here is root's, which the rule trusts")
	}
	old := mkdirSelf
	mkdirSelf = func() uint32 { return 0 }
	defer func() { mkdirSelf = old }()
	base, victim := t.TempDir(), t.TempDir()
	os.Symlink(victim, filepath.Join(base, "sub"))
	errs := MakeDirectories([]Spec{{Path: filepath.Join(base, "sub", "d"), Trigger: TriggerChanged}}, 0o755)
	if len(errs) == 0 {
		t.Error("followed a service user's symlink")
	}
	if _, err := os.Lstat(filepath.Join(victim, "d")); err == nil {
		t.Fatal("directory made in the link's target")
	}
}
