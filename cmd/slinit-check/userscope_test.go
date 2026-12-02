package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// slinit-check --user judges a configuration as slinit -u loads it: a
// depends-on naming a system unit is not found, one naming a user unit
// is, from the user unit directories under the user's XDG variables.
func TestCheckLoaderUserScope(t *testing.T) {
	root := t.TempDir()
	native := filepath.Join(root, "slinit.d")
	sysUnits := filepath.Join(root, "system")
	cfgHome := filepath.Join(root, "cfg")
	userUnits := filepath.Join(cfgHome, "systemd", "user")
	for _, d := range []string{native, sysUnits, userUnits} {
		os.MkdirAll(d, 0o755)
	}
	os.WriteFile(filepath.Join(native, "app"), []byte("type = process\ncommand = /bin/true\ndepends-on: sysprobe\n"), 0o644)
	os.WriteFile(filepath.Join(native, "uapp"), []byte("type = process\ncommand = /bin/true\ndepends-on: userprobe\n"), 0o644)
	os.WriteFile(filepath.Join(sysUnits, "sysprobe.service"), []byte("[Service]\nExecStart=/bin/true\n"), 0o644)
	os.WriteFile(filepath.Join(userUnits, "userprobe.service"), []byte("[Service]\nExecStart=/bin/true\n"), 0o644)
	saved := config.DefaultSystemdDirs
	config.DefaultSystemdDirs = []string{sysUnits}
	defer func() { config.DefaultSystemdDirs = saved }()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "rt"))

	set := service.NewServiceSet(logging.New(logging.LevelError))
	l := newCheckLoader(set, []string{native}, true)
	if _, err := l.LoadService("app"); err == nil {
		t.Error("--user resolved a system unit")
	}
	if _, err := l.LoadService("uapp"); err != nil {
		t.Errorf("--user did not find the user unit: %v", err)
	}
	set = service.NewServiceSet(logging.New(logging.LevelError))
	if _, err := newCheckLoader(set, []string{native}, false).LoadService("app"); err != nil {
		t.Errorf("system check: %v", err)
	}
}
