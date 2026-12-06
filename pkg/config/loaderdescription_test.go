package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// Description reads what LoadService would install, overlays and the
// systemd fallback included, without loading the service or its
// dependencies, and leaves the set empty.
func TestLoaderDescription(t *testing.T) {
	dir, conf, units := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(p, body string) {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "web"), "type = process\ncommand = /bin/true\ndepends-on: missing\n")
	write(filepath.Join(conf, "web"), "private-tmp = yes\n")
	write(filepath.Join(units, "unitsvc.service"), "[Service]\nExecStart=/bin/true\nProtectSystem=strict\n")

	set := service.NewServiceSet(logging.New(logging.LevelError))
	dl := NewDirLoader(set, []string{dir})
	dl.SetOverlayDirs([]string{conf})
	dl.SetSystemdDirs([]string{units})

	d, path, err := dl.Description("web")
	if err != nil || path != filepath.Join(dir, "web") || !d.PrivateTmp {
		t.Fatalf("web: %v %q private-tmp %v; want the file with its overlay", err, path, d != nil && d.PrivateTmp)
	}
	d, path, err = dl.Description("unitsvc")
	if err != nil || path != filepath.Join(units, "unitsvc.service") || d.ProtectSystem != "strict" {
		t.Fatalf("unitsvc: %v %q; want the systemd unit, converted", err, path)
	}
	if _, _, err := dl.Description("nosuch"); !errors.Is(err, ErrServiceNotFound) {
		t.Errorf("nosuch: %v, want not found", err)
	}
	if n := len(set.ListServices()); n != 0 {
		t.Errorf("%d services loaded, want none", n)
	}
}
