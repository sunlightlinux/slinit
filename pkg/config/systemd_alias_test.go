package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A name whose unit is an alias symlink (dbus.service -> dbus-broker.service,
// as the dbus-broker package and systemctl enable make it) is the target
// unit, loaded once under its own name: it used to load a second copy
// of the unit under the alias, without the target's drop-ins.
func TestDirLoaderFollowsSystemdAliasSymlink(t *testing.T) {
	root := t.TempDir()
	etc := filepath.Join(root, "etc")
	lib := filepath.Join(root, "lib")
	writeUnit(t, lib, "dbus-broker.service", "[Service]\nExecStart=/usr/bin/dbus-broker-launch\n[Install]\nAlias=dbus.service\n")
	os.MkdirAll(filepath.Join(lib, "dbus-broker.service.d"), 0o755)
	writeUnit(t, filepath.Join(lib, "dbus-broker.service.d"), "x.conf", "[Service]\nRestart=no\n")
	os.MkdirAll(etc, 0o755)
	if err := os.Symlink(filepath.Join(lib, "dbus-broker.service"), filepath.Join(etc, "dbus.service")); err != nil {
		t.Fatal(err)
	}
	writeUnit(t, lib, "pw.service", "[Unit]\nRequires=dbus.service\nAfter=dbus.service\n[Service]\nExecStart=/usr/bin/pw\n")

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{filepath.Join(root, "slinit.d")})
	dl.SetSystemdDirs([]string{etc, lib})
	set.SetLoader(dl)

	byAlias, err := dl.LoadService("dbus")
	if err != nil {
		t.Fatal(err)
	}
	if byAlias.Name() != "dbus-broker" {
		t.Fatalf("loaded %q, want dbus-broker", byAlias.Name())
	}
	byName, err := dl.LoadService("dbus-broker")
	if err != nil || byName != byAlias {
		t.Fatalf("dbus-broker is another service (%v)", err)
	}
	if set.FindService("dbus", false) != byAlias {
		t.Error("the alias does not find the service")
	}
	pw, err := dl.LoadService("pw")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range pw.Record().Dependencies() {
		if d.To == byAlias {
			found = true
		}
	}
	if !found {
		t.Error("Requires=dbus.service does not reach dbus-broker")
	}
	if len(set.ListServices()) != 2 {
		t.Errorf("%d services loaded, want 2 (no copy under the alias)", len(set.ListServices()))
	}
}

// foo.service and foo are one unit to systemd. Loaded under both names
// the unit became two services, each running its own copy of the daemon.
func TestDirLoaderServiceSuffixIsTheSameService(t *testing.T) {
	root := t.TempDir()
	lib := filepath.Join(root, "lib")
	native := filepath.Join(root, "slinit.d")
	writeUnit(t, lib, "sshd.service", "[Service]\nExecStart=/usr/sbin/sshd -D\n")
	writeUnit(t, native, "web", "type = process\ncommand = /bin/web\n")
	// A description that really has the name keeps it.
	writeUnit(t, native, "odd.service", "type = process\ncommand = /bin/odd\n")

	set := service.NewServiceSet(&testConsumerLogger{})
	dl := NewDirLoader(set, []string{native})
	dl.SetSystemdDirs([]string{lib})
	set.SetLoader(dl)

	for _, order := range [][2]string{{"sshd.service", "sshd"}, {"web", "web.service"}} {
		first, err := dl.LoadService(order[0])
		if err != nil {
			t.Fatalf("load %s: %v", order[0], err)
		}
		second, err := dl.LoadService(order[1])
		if err != nil {
			t.Fatalf("load %s: %v", order[1], err)
		}
		want := strings.TrimSuffix(order[0], ".service")
		if first != second || first.Name() != want {
			t.Errorf("%s and %s: services %q and %q, want the one service %q", order[0], order[1], first.Name(), second.Name(), want)
		}
		if set.FindService(want+".service", false) != first {
			t.Errorf("%s.service does not find the service", want)
		}
	}
	odd, err := dl.LoadService("odd.service")
	if err != nil || odd.Name() != "odd.service" {
		t.Errorf("a description named odd.service: loaded %v, %v", odd, err)
	}
	if _, err := dl.LoadService("nosuch.service"); err == nil || !errors.Is(err, ErrServiceNotFound) {
		t.Errorf("nosuch.service: %v, want not found", err)
	}
	if n := len(set.ListServices()); n != 3 {
		t.Errorf("%d services loaded, want 3 (sshd, web, odd.service)", n)
	}
}
