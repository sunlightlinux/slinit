package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// NeedsReload is yes once a reload would read something else, no after that
// reload, and never no when that cannot be told.
func TestNeedsReload(t *testing.T) {
	const native, unit = "type = process\ncommand = /bin/sleep 100\n", "[Service]\nExecStart=/bin/sleep 100\n"
	for _, tc := range []struct {
		name, svc string
		do        func(t *testing.T, root string)
		refused   bool // the reload then refuses the service
	}{
		{"native: changed", "web", func(t *testing.T, r string) { writeTree(t, r+"/slinit.d/web", native+"nice = 1\n") }, false},
		{"native: an older one", "web", func(t *testing.T, r string) { setAge(t, r+"/slinit.d/web", 48*time.Hour) }, false},
		{"native: removed", "web", func(t *testing.T, r string) { remove(t, r+"/slinit.d/web") }, true},
		{"native: masked", "web", func(t *testing.T, r string) {
			remove(t, r+"/slinit.d/web")
			link(t, "/dev/null", r+"/slinit.d/web")
		}, true},
		{"native: masked in a higher directory", "web", func(t *testing.T, r string) { link(t, "/dev/null", r+"/etc/web") }, true},
		{"native: masked as web.service", "web", func(t *testing.T, r string) { link(t, "/dev/null", r+"/etc/web.service") }, true},
		{"native: one in a higher directory", "web", func(t *testing.T, r string) { writeTree(t, r+"/etc/web", native) }, false},
		{"native: overlay added", "bare", func(t *testing.T, r string) { writeTree(t, r+"/conf.d/bare", "nice = 2\n") }, false},
		{"native: overlay changed", "web", func(t *testing.T, r string) { writeTree(t, r+"/conf.d/web", "nice = 3\n# more\n") }, false},
		{"native: overlay removed", "web", func(t *testing.T, r string) { remove(t, r+"/conf.d/web") }, false},
		{"native: override added", "web", func(t *testing.T, r string) { writeTree(t, r+"/slinit.d/web.override", "nice = 2\n") }, false},
		{"native: include changed", "web", func(t *testing.T, r string) { writeTree(t, r+"/slinit.d/part", "# longer\nnice = 5\n") }, false},
		{"native: optional include added", "web", func(t *testing.T, r string) { writeTree(t, r+"/slinit.d/later", "nice = 5\n") }, false},
		{"unit: changed", "real", func(t *testing.T, r string) { writeTree(t, r+"/lib/real.service", unit+"Nice=4\n") }, false},
		{"unit: masked", "real", func(t *testing.T, r string) { link(t, "/dev/null", r+"/units/real.service") }, true},
		{"unit: hidden by a native one", "real", func(t *testing.T, r string) { writeTree(t, r+"/slinit.d/real", native) }, false},
		{"unit: drop-in added", "real", func(t *testing.T, r string) { writeTree(t, r+"/units/real.service.d/b.conf", "[Service]\nNice=1\n") }, false},
		{"unit: drop-in changed", "real", func(t *testing.T, r string) {
			writeTree(t, r+"/lib/real.service.d/a.conf", "[Service]\nNice=1\n# more\n")
		}, false},
		{"unit: drop-in removed", "real", func(t *testing.T, r string) { remove(t, r+"/lib/real.service.d/a.conf") }, false},
		{"unit: another name's drop-in added", "real", func(t *testing.T, r string) {
			writeTree(t, r+"/units/other.service.d/b.conf", "[Service]\nNice=1\n")
		}, false},
		{"unit: another name's drop-in changed", "real", func(t *testing.T, r string) {
			writeTree(t, r+"/lib/other.service.d/o.conf", "[Service]\nUMask=0077\n# more\n")
		}, false},
		{"unit: another name's drop-in removed", "real", func(t *testing.T, r string) { remove(t, r+"/lib/other.service.d/o.conf") }, false},
		{"unit: the other name removed", "real", func(t *testing.T, r string) { remove(t, r+"/lib/other.service") }, false},
		{"unit: service.d added", "real", func(t *testing.T, r string) { writeTree(t, r+"/units/service.d/b.conf", "[Service]\nNice=1\n") }, false},
		{"unit: path unit added", "real", func(t *testing.T, r string) {
			writeTree(t, r+"/units/real.path", "[Path]\nPathExists="+r+"/never\n")
		}, false},
		{"unit: timer changed", "real", func(t *testing.T, r string) {
			writeTree(t, r+"/lib/real.timer", "[Timer]\nOnCalendar=*-01-01 00:00:00\n# more\n")
		}, false},
		{"unit: timer's drop-in added", "real", func(t *testing.T, r string) {
			writeTree(t, r+"/units/real.timer.d/b.conf", "[Timer]\nPersistent=no\n")
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for p, text := range map[string]string{
				"slinit.d/web":               native + "@include-opt later\n@include part\n",
				"slinit.d/part":              "nice = 5\n",
				"slinit.d/bare":              native,
				"conf.d/web":                 "nice = 3\n",
				"lib/real.service":           unit,
				"lib/real.service.d/a.conf":  "[Service]\nNice=1\n",
				"lib/other.service.d/o.conf": "[Service]\nUMask=0077\n",
				"lib/real.timer":             "[Timer]\nOnCalendar=*-01-01 00:00:00\n",
			} {
				writeTree(t, filepath.Join(root, p), text)
			}
			link(t, "real.service", root+"/lib/other.service")
			set := service.NewServiceSet(&testReloadLogger{})
			dl := NewDirLoader(set, []string{root + "/etc", root + "/slinit.d"})
			dl.SetOverlayDirs([]string{root + "/conf.d"})
			dl.SetSystemdDirs([]string{root + "/units", root + "/lib"})
			svc, err := dl.LoadService(tc.svc)
			if err != nil {
				t.Fatal(err)
			}
			says := func(want string) {
				t.Helper()
				got := "unknown"
				if changed, known := svc.Record().NeedsReload(); changed {
					got = "yes"
				} else if known {
					got = "no"
				}
				if got != want {
					t.Errorf("needs a reload: %s, want %s", got, want)
				}
			}
			says("no")
			tc.do(t, root)
			says("yes")
			if svc, err = dl.ReloadService(svc); (err != nil) != tc.refused {
				t.Fatalf("reload: %v", err)
			}
			if !tc.refused {
				says("no")
			}
		})
	}
}

// What cannot be looked at is not known to be the same.
func TestNeedsReloadUnknown(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root+"/real.service", "[Service]\nExecStart=/bin/true\n")
	set := service.NewServiceSet(&testReloadLogger{})
	dl := NewDirLoader(set, nil)
	dl.SetSystemdDirs([]string{root})
	svc, err := dl.LoadService("real")
	if err != nil {
		t.Fatal(err)
	}
	read := readDropinDir
	t.Cleanup(func() { readDropinDir = read })
	readDropinDir = func(dir string) ([]fs.DirEntry, error) {
		if filepath.Base(dir) == "real.service.d" {
			return nil, &fs.PathError{Op: "open", Path: dir, Err: syscall.EIO}
		}
		return read(dir)
	}
	if changed, known := svc.Record().NeedsReload(); changed || known {
		t.Errorf("a drop-in directory that cannot be listed: changed %v, known %v", changed, known)
	}
	setAge(t, root+"/real.service", 48*time.Hour)
	if changed, _ := svc.Record().NeedsReload(); !changed {
		t.Error("the unit itself did change")
	}
	bare := service.NewInternalService(set, "bare")
	if changed, known := bare.Record().NeedsReload(); changed || !known {
		t.Errorf("a service with no file: changed %v, known %v", changed, known)
	}
	bare.Record().SetServiceFile(root + "/real.service")
	if _, known := bare.Record().NeedsReload(); known {
		t.Error("a file nobody noted is known to be the same")
	}
}

// The kernel's files and a mask have no time to go by, only being there.
func TestStampFileVirtual(t *testing.T) {
	for _, p := range []string{"/proc/self/status", "/sys/kernel", "/dev/null"} {
		if s := stampFile(p); !s.there || s.mtime != 0 || s.size != 0 {
			t.Errorf("%s: %+v", p, s)
		}
	}
}

func setAge(t *testing.T, path string, age time.Duration) {
	t.Helper()
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
