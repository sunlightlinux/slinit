package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// slinit-check did not enable the systemd and init.d fallbacks PID 1
// enables, so a depends-on naming a systemd unit was an ERROR here
// although the daemon loads it.
func TestCheckLoaderFindsSystemdUnits(t *testing.T) {
	native := t.TempDir()
	units := t.TempDir()
	if err := os.WriteFile(filepath.Join(native, "app"),
		[]byte("type = process\ncommand = /bin/true\ndepends-on: probe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(units, "probe.service"),
		[]byte("[Service]\nExecStart=/bin/true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved := config.DefaultSystemdDirs
	config.DefaultSystemdDirs = []string{units}
	defer func() { config.DefaultSystemdDirs = saved }()

	set := service.NewServiceSet(logging.New(logging.LevelError))
	if _, err := newCheckLoader(set, []string{native}, false).LoadService("app"); err != nil {
		t.Fatalf("app depends on a systemd unit PID 1 would load: %v", err)
	}
}

// A description with two bad lines got one ERROR and "1 error(s)":
// fixing restart revealed stop-timeout on the next run. Every bad line
// is one error now.
func TestCheckReportsEveryParseError(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "bad"),
		[]byte("type = process\ncommand = /bin/true\nrestart = maybe\nstop-timeout = abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set := service.NewServiceSet(logging.New(logging.LevelError))
	_, err := newCheckLoader(set, []string{dir}, false).LoadService("bad")
	errs := loadErrors(err)
	if len(errs) != 2 || !strings.Contains(errs[0].Error(), "restart") || !strings.Contains(errs[1].Error(), "stop-timeout") {
		t.Errorf("errors %q", errs)
	}
	// Through a dependency, each keeps the load's context.
	if err := os.WriteFile(filepath.Join(dir, "top"), []byte("type = internal\ndepends-on: bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set = service.NewServiceSet(logging.New(logging.LevelError))
	_, err = newCheckLoader(set, []string{dir}, false).LoadService("top")
	errs = loadErrors(err)
	if len(errs) != 2 || !strings.HasPrefix(errs[1].Error(), "loading dependency 'bad' for service 'top': ") ||
		!strings.Contains(errs[1].Error(), "stop-timeout") {
		t.Errorf("through a dependency: %q", errs)
	}
	if errs := loadErrors(errors.New("one")); len(errs) != 1 {
		t.Errorf("a single error: %q", errs)
	}
}
