package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Loading runs with the loader's lock held, and a start or reload of
// any service waits for it. A FIFO where a description, overlay,
// override, include or executable in an init.d directory is read blocked
// the open until something opened its other end. Each now fails the
// load with "not a regular file".
func TestLoadServiceFIFODoesNotBlock(t *testing.T) {
	cases := []struct {
		name  string
		setup func(dl *DirLoader, dir string) string // returns the FIFO
	}{
		{"description", func(_ *DirLoader, dir string) string {
			return filepath.Join(dir, "svc")
		}},
		{"include", func(_ *DirLoader, dir string) string {
			p := filepath.Join(dir, "inc")
			writeFile(t, filepath.Join(dir, "svc"), "type = internal\n@include "+p+"\n")
			return p
		}},
		{"override", func(_ *DirLoader, dir string) string {
			writeFile(t, filepath.Join(dir, "svc"), "type = internal\n")
			return filepath.Join(dir, "svc.override")
		}},
		{"overlay", func(dl *DirLoader, dir string) string {
			writeFile(t, filepath.Join(dir, "svc"), "type = internal\n")
			od := t.TempDir()
			dl.SetOverlayDirs([]string{od})
			return filepath.Join(od, "svc")
		}},
		{"init.d script", func(dl *DirLoader, dir string) string {
			id := t.TempDir()
			dl.SetInitDDirs([]string{id})
			return filepath.Join(id, "svc")
		}},
	}
	// A systemd unit's drop-in, and one of its timer's, are read there too.
	unitDir := func(dl *DirLoader, body string) string {
		ud := t.TempDir()
		dl.SetSystemdDirs([]string{ud})
		writeFile(t, filepath.Join(ud, "svc.service"), body)
		return ud
	}
	cases = append(cases, struct {
		name  string
		setup func(dl *DirLoader, dir string) string
	}{"systemd drop-in", func(dl *DirLoader, _ string) string {
		d := filepath.Join(unitDir(dl, "[Service]\nExecStart=/bin/true\n"), "svc.service.d")
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(d, "10-x.conf")
	}})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			dl := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), []string{dir})
			fifo := c.setup(dl, dir)
			// 0755: an init.d script is only looked at when executable.
			if err := syscall.Mkfifo(fifo, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(fifo, 0o755); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := dl.LoadService("svc")
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("loaded through a FIFO")
				}
				if c.name != "init.d script" && !strings.Contains(err.Error(), "not a regular file") {
					t.Errorf("err %v, want not a regular file", err)
				}
			case <-time.After(2 * time.Second):
				if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
					f.Close()
				}
				<-done
				t.Fatal("LoadService blocked on a FIFO")
			}
		})
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// An override that is a symlink to /dev/null still reads as an empty
// file. A description that is one is a mask since 4.6.0 (slinitctl
// mask), refused as a masked systemd unit is.
func TestLoadServiceDevNullStillEmpty(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "svc"), "type = internal\n")
	if err := os.Symlink(os.DevNull, filepath.Join(dir, "svc.override")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(os.DevNull, filepath.Join(dir, "empty")); err != nil {
		t.Fatal(err)
	}
	dl := NewDirLoader(service.NewServiceSet(&testReloadLogger{}), []string{dir})
	if _, err := dl.LoadService("svc"); err != nil {
		t.Errorf("svc with a /dev/null override: %v", err)
	}
	if _, err := dl.LoadService("empty"); !errors.Is(err, ErrServiceMasked) {
		t.Errorf("a description linked to /dev/null is a mask: %v", err)
	}
}

// A timer's or a socket's FIFO drop-in does not block either; the unit
// is left out with a warning, as any that cannot be read.
func TestTriggerUnitFIFODoesNotBlock(t *testing.T) {
	for _, kind := range []struct{ suffix, body string }{
		{".timer", "[Timer]\nOnCalendar=daily\n"},
		{".path", "[Path]\nPathExists=/x\n"},
		{".socket", "[Socket]\nListenStream=/run/x.sock\n"},
	} {
		t.Run(kind.suffix, func(t *testing.T) {
			dir := t.TempDir()
			unit := filepath.Join(dir, "svc.service")
			writeFile(t, unit, "[Service]\nExecStart=/bin/true\n")
			writeFile(t, filepath.Join(dir, "svc"+kind.suffix), kind.body)
			fifo := filepath.Join(dir, "svc"+kind.suffix+".d", "10-x.conf")
			if err := os.Mkdir(filepath.Dir(fifo), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(fifo, 0o644); err != nil {
				t.Fatal(err)
			}
			done := make(chan []SystemdWarning, 1)
			go func() {
				_, warns, _ := ConvertSystemdUnitIn(unit, []string{dir})
				done <- warns
			}()
			select {
			case warns := <-done:
				for _, w := range warns {
					if strings.Contains(w.Msg, "not a regular file") {
						return
					}
				}
				t.Errorf("no warning about the FIFO: %v", warns)
			case <-time.After(5 * time.Second):
				if f, err := os.OpenFile(fifo, os.O_RDWR, 0); err == nil {
					f.Close()
				}
				<-done
				t.Fatal("the conversion blocked on a FIFO")
			}
		})
	}
}

// A dangling drop-in of a trigger unit is warned about, and the unit's
// other settings still count.
func TestTriggerUnitDanglingDropin(t *testing.T) {
	render := func(cfg *SystemdConfig) string {
		var b strings.Builder
		EmitSlinitFile(&b, cfg)
		return b.String()
	}
	for _, kind := range []struct{ suffix, body string }{
		{".timer", "[Timer]\nOnCalendar=daily\n"},
		{".path", "[Path]\nPathExists=/x\n"},
		{".socket", "[Socket]\nListenStream=/run/x.sock\n"},
	} {
		t.Run(kind.suffix, func(t *testing.T) {
			dir := t.TempDir()
			unit := filepath.Join(dir, "svc.service")
			writeFile(t, unit, "[Service]\nExecStart=/bin/true\n")
			trigger := filepath.Join(dir, "svc"+kind.suffix)
			writeFile(t, trigger, kind.body)
			plain, _, err := ConvertSystemdUnitIn(unit, []string{dir})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(trigger+".d", 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(trigger+".d", "10-gone.conf")); err != nil {
				t.Fatal(err)
			}
			cfg, warns, err := ConvertSystemdUnitIn(unit, []string{dir})
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, w := range warns {
				if w.Level == "WARN" && strings.Contains(w.Msg, "10-gone.conf") {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%d warnings name the dangling drop-in, want 1: %v", n, warns)
			}
			if got, want := render(cfg), render(plain); got != want {
				t.Errorf("the description changed:\n%s\nwant:\n%s", got, want)
			}
		})
	}
}

// A drop-in whose target is gone is left out with a warning, as systemd
// leaves it out; it used to refuse the whole unit. One that exists and
// cannot be read as a file still refuses it.
func TestSystemdDanglingDropin(t *testing.T) {
	dir := t.TempDir()
	unit := filepath.Join(dir, "svc.service")
	writeFile(t, unit, "[Service]\nExecStart=/bin/true\n")
	d := unit + ".d"
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(d, "10-gone.conf")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(d, "20-user.conf"), "[Service]\nUser=nobody\n")
	cfg, warns, err := ConvertSystemdUnitIn(unit, []string{dir})
	if err != nil {
		t.Fatalf("a dangling drop-in refused the unit: %v", err)
	}
	if cfg.runAs != "nobody" {
		t.Errorf("run-as %q: the drop-in after the dangling one was not read", cfg.runAs)
	}
	warned := false
	for _, w := range warns {
		warned = warned || w.Level == "WARN" && strings.Contains(w.Msg, "10-gone.conf")
	}
	if !warned {
		t.Errorf("no warning names the dangling drop-in: %v", warns)
	}
	if err := os.Mkdir(filepath.Join(d, "30-dir.conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ConvertSystemdUnitIn(unit, []string{dir}); err == nil {
		t.Error("a drop-in that is a directory did not refuse the unit")
	}
}

// A line longer than 1 MiB ended the reading of the unit in silence:
// User= below it was not seen, and the service would have run as root.
func TestSystemdLongLine(t *testing.T) {
	unit := filepath.Join(t.TempDir(), "svc.service")
	writeFile(t, unit, "[Service]\nExecStart=/bin/true\nX-Data="+strings.Repeat("x", 2<<20)+"\nUser=nobody\n")
	cfg, _, err := ConvertSystemdUnit(unit)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.runAs != "nobody" {
		t.Errorf("run-as %q after a long line, want nobody", cfg.runAs)
	}
}
