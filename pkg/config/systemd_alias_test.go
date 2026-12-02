package config

import (
	"os"
	"path/filepath"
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
