package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func link(t *testing.T, to, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(to, path); err != nil {
		t.Fatal(err)
	}
}

// Every symlink to a unit in the unit directories is another name of it;
// one that a file or a mask of a higher directory hides, or that leads out
// of them, is not.
func TestSystemdUnitNames(t *testing.T) {
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	unit := "[Service]\nExecStart=/bin/true\n"
	for _, n := range []string{"broker.service", "getty@.service", "other.service", "broker.socket"} {
		writeTree(t, filepath.Join(lib, n), unit)
	}
	writeTree(t, filepath.Join(root, "opt", "outside.service"), unit)
	link(t, filepath.Join(lib, "broker.service"), filepath.Join(etc, "bus.service"))
	link(t, "broker.service", filepath.Join(lib, "bus-old.service"))
	link(t, "bus-old.service", filepath.Join(lib, "bus-older.service"))
	link(t, "broker.service", filepath.Join(lib, "hidden.service"))
	writeTree(t, filepath.Join(etc, "hidden.service"), unit)
	link(t, "broker.service", filepath.Join(lib, "masked.service"))
	link(t, "/dev/null", filepath.Join(etc, "masked.service"))
	link(t, "broker.service", filepath.Join(lib, "wrong.socket"))
	link(t, "broker.service", filepath.Join(lib, "wrong@x.service"))
	link(t, filepath.Join(root, "opt", "outside.service"), filepath.Join(etc, "linked.service"))
	// What it is called there may be a unit of these directories, too.
	writeTree(t, filepath.Join(root, "opt", "other.service"), unit)
	link(t, filepath.Join(root, "opt", "other.service"), filepath.Join(etc, "mine.service"))
	link(t, "../opt/other.service", filepath.Join(etc, "mine-rel.service"))
	link(t, "mine.service", filepath.Join(etc, "mine-too.service"))
	// The unit directory by another path.
	link(t, "lib", filepath.Join(root, "lib64"))
	link(t, "../lib64/broker.socket", filepath.Join(etc, "bus.socket"))
	link(t, "getty@.service", filepath.Join(lib, "autovt@.service"))
	link(t, filepath.Join(lib, "getty@.service"), filepath.Join(etc, "console@tty1.service"))
	link(t, "loop-b.service", filepath.Join(lib, "loop-a.service"))
	link(t, "loop-a.service", filepath.Join(lib, "loop-b.service"))
	bus := []string{"bus-old.service", "bus-older.service", "bus.service"}
	for _, tc := range []struct {
		unit, id string
		aliases  []string
	}{
		{"broker.service", "broker.service", bus},
		{"bus-older.service", "broker.service", bus},
		{"other.service", "other.service", nil},
		{"hidden.service", "hidden.service", nil},
		{"linked.service", "linked.service", nil},
		{"outside.service", "outside.service", nil},
		{"getty@tty1.service", "getty@tty1.service", []string{"autovt@tty1.service", "console@tty1.service"}},
		{"getty@tty2.service", "getty@tty2.service", []string{"autovt@tty2.service"}},
		{"autovt@tty2.service", "getty@tty2.service", []string{"autovt@tty2.service"}},
		{"mine.service", "mine.service", []string{"mine-too.service"}},
		{"mine-rel.service", "mine-rel.service", nil},
		{"broker.socket", "broker.socket", []string{"bus.socket"}},
		{"loop-a.service", "loop-a.service", nil},
		{"none.service", "none.service", nil},
	} {
		id, aliases, err := systemdUnitNames([]string{etc, lib, etc}, tc.unit)
		if err != nil || id != tc.id || !slices.Equal(aliases, tc.aliases) {
			t.Errorf("%s: %s, other names %q, %v; want %s, %q", tc.unit, id, aliases, err, tc.id, tc.aliases)
		}
	}
}

// A link out of the unit directories is a service of its own, loaded under
// the link's name from the file it leads to, though a unit of that file's
// name is there as well.
func TestSystemdLinkedUnitIsNoAlias(t *testing.T) {
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	writeTree(t, filepath.Join(lib, "app.service"), "[Unit]\nDescription=packaged\n[Service]\nExecStart=/bin/true\n")
	writeTree(t, filepath.Join(lib, "app@.service"), "[Unit]\nDescription=packaged\n[Service]\nExecStart=/bin/true\n")
	for _, n := range []string{"app.service", "app@.service"} {
		writeTree(t, filepath.Join(root, "opt", n), "[Unit]\nDescription=mine\n[Service]\nExecStart=/bin/true\n")
	}
	link(t, filepath.Join(root, "opt", "app.service"), filepath.Join(etc, "mine.service"))
	link(t, filepath.Join(root, "opt", "app@.service"), filepath.Join(etc, "mine@.service"))
	link(t, "mine.service", filepath.Join(etc, "also.service"))
	writeTree(t, filepath.Join(etc, "mine.service.d", "x.conf"), "[Service]\nNoNewPrivileges=yes\n")

	ss := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(ss, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{etc, lib})
	ss.SetLoader(dl)
	for _, tc := range []struct{ ask, name, desc, nnp string }{
		{"mine", "mine", "mine", "yes"},
		{"also", "mine", "mine", "yes"},
		{"mine@x", "mine@x", "mine", "no"},
		{"app", "app", "packaged", "no"},
	} {
		svc, err := dl.LoadService(tc.ask)
		if err != nil {
			t.Fatal(err)
		}
		show := service.RenderShow(svc)
		if svc.Name() != tc.name || !strings.Contains(show, "Description="+tc.desc+"\n") ||
			strings.Contains(show, "NoNewPrivileges=yes\n") != (tc.nnp == "yes") {
			t.Errorf("%s was loaded as %s:\n%s", tc.ask, svc.Name(), show)
		}
	}
}

// A drop-in written for another name of the unit, where `systemctl edit`
// of that name puts it, is applied under whichever name the service is
// loaded; one of the unit's own name wins over it.
func TestSystemdDropinsOfAliases(t *testing.T) {
	root := t.TempDir()
	etc, lib := filepath.Join(root, "etc"), filepath.Join(root, "lib")
	writeTree(t, filepath.Join(lib, "broker.service"), "[Service]\nExecStart=/bin/true\n")
	link(t, filepath.Join(lib, "broker.service"), filepath.Join(etc, "bus.service"))
	writeTree(t, filepath.Join(etc, "bus.service.d", "override.conf"), "[Service]\nNoNewPrivileges=yes\n")
	writeTree(t, filepath.Join(etc, "bus.service.d", "10-x.conf"), "[Unit]\nDescription=of the alias\n")
	writeTree(t, filepath.Join(lib, "broker.service.d", "10-x.conf"), "[Unit]\nDescription=own\n")
	// The least specific, wherever it is.
	writeTree(t, filepath.Join(etc, "service.d", "10-x.conf"), "[Unit]\nDescription=of every service\n")
	writeTree(t, filepath.Join(etc, "service.d", "override.conf"), "[Unit]\nDescription=of every service\n")

	for _, name := range []string{"broker", "bus"} {
		ss := service.NewServiceSet(&testConsumerLogger{})
		dl := NewDirLoader(ss, []string{filepath.Join(root, "slinit.d")})
		dl.SetSystemdDirs([]string{etc, lib})
		ss.SetLoader(dl)
		svc, err := dl.LoadService(name)
		if err != nil {
			t.Fatal(err)
		}
		show := service.RenderShow(svc)
		if !strings.Contains(show, "NoNewPrivileges=yes\n") || !strings.Contains(show, "Description=own\n") {
			t.Errorf("loaded as %s:\n%s", name, show)
		}
	}
}

// A new link, and one taken away, is seen at the next read.
func TestSystemdUnitNamesFollowTheDirectory(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, filepath.Join(dir, "a.service"), "[Service]\nExecStart=/bin/true\n")
	names := func() []string {
		t.Helper()
		_, aliases, err := systemdUnitNames([]string{dir}, "a.service")
		if err != nil {
			t.Fatal(err)
		}
		return aliases
	}
	if got := names(); len(got) != 0 {
		t.Errorf("no link yet: %q", got)
	}
	link(t, "a.service", filepath.Join(dir, "b.service"))
	if got := names(); !slices.Equal(got, []string{"b.service"}) {
		t.Errorf("after the link: %q", got)
	}
	if err := os.Remove(filepath.Join(dir, "b.service")); err != nil {
		t.Fatal(err)
	}
	if got := names(); len(got) != 0 {
		t.Errorf("after its removal: %q", got)
	}
}

// What is kept of a directory is not used for one that was changed and given
// its old time back, as rsync and tar do, nor for another of the same time
// that a symlink of its name now leads to.
func TestUnitDirectoryWithItsOldTime(t *testing.T) {
	root := t.TempDir()
	at := time.Now().Add(-time.Hour)
	fill := func(dir, alias string) {
		t.Helper()
		writeTree(t, filepath.Join(dir, "a.service"), "[Service]\nExecStart=/bin/true\n")
		link(t, "a.service", filepath.Join(dir, alias+".service"))
		writeTree(t, filepath.Join(dir, alias+".timer"), "[Timer]\nUnit=a.service\n")
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(root, "dir")
	check := func(when string, want ...string) {
		t.Helper()
		if _, got, err := systemdUnitNames([]string{dir}, "a.service"); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: other names %q, %v; want %q", when, got, err, want)
		}
		if got := len(triggerLinksIn(dir)); got != len(want) {
			t.Errorf("%s: %d timers, want %d", when, got, len(want))
		}
	}
	fill(filepath.Join(root, "one"), "b")
	fill(filepath.Join(root, "two"), "x")
	link(t, "one", dir)
	check("at first", "b.service")
	// The change time moves in ticks of the clock, some milliseconds.
	was := changeTime(t, dir)
	link(t, "a.service", filepath.Join(dir, "c.service"))
	writeTree(t, filepath.Join(dir, "c.timer"), "[Timer]\nUnit=a.service\n")
	for now := was; now == was; now = changeTime(t, dir) {
		if err := os.Chtimes(dir, at, at); err != nil {
			t.Fatal(err)
		}
	}
	check("with a link and a timer more", "b.service", "c.service")
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	link(t, "two", dir)
	check("led to another directory", "x.service")
}

func changeTime(t *testing.T, dir string) syscall.Timespec {
	t.Helper()
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Sys().(*syscall.Stat_t).Ctim
}
