package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A unit directory made after the loader was set up is searched too:
// /run/systemd/system often comes after the boot.
func TestUnitDirectoryMadeLater(t *testing.T) {
	root := t.TempDir()
	late := filepath.Join(root, "late")
	scope := testUserScope(t, nil)
	scope.UnitDirs = []string{late}
	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{t.TempDir()})
	dl.EnableDefaultFallbackDirs(scope)
	set.SetLoader(dl)
	if _, err := set.LoadService("foo"); err == nil {
		t.Fatal("foo was loaded with no unit of that name")
	}
	if err := os.Mkdir(late, 0o755); err != nil {
		t.Fatal(err)
	}
	writeUnit(t, late, "foo.service", "[Service]\nExecStart=/bin/true\n")
	if _, err := set.LoadService("foo"); err != nil {
		t.Errorf("a unit in a directory made later: %v", err)
	}
}
