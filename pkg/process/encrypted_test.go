package process

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDeviceEncrypted(t *testing.T) {
	sys := t.TempDir()
	// dev makes a device's sysfs directory: its dm name, "" for a disk, and
	// what it is built on.
	dev := func(name, uuid string, on ...string) {
		t.Helper()
		dir := filepath.Join(sys, name)
		if err := os.MkdirAll(filepath.Join(dir, "slaves"), 0o755); err != nil {
			t.Fatal(err)
		}
		if uuid != "" {
			if err := os.Mkdir(filepath.Join(dir, "dm"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "dm", "uuid"), []byte(uuid+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for _, s := range on {
			if err := os.Symlink("../../"+s, filepath.Join(dir, "slaves", s)); err != nil {
				t.Fatal(err)
			}
		}
	}
	dev("sda", "")
	if err := os.Mkdir(filepath.Join(sys, "sda1"), 0o755); err != nil { // a partition has no slaves/
		t.Fatal(err)
	}
	dev("luks", "CRYPT-LUKS2-0123-root", "sda1")
	dev("plain", "CRYPT-PLAIN-swap", "sda")
	dev("lvm-on-luks", "LVM-abc", "luks")
	dev("lvm-on-disk", "LVM-abd", "sda")
	dev("raid-half", "", "luks", "sda")
	dev("raid-whole", "", "luks", "plain")
	dev("verity", "CRYPT-VERITY-1-usr", "sda1")
	dev("verity-on-luks", "CRYPT-VERITY-2-usr", "luks")
	dev("integrity", "CRYPT-INTEGRITY-x", "sda1")
	dev("helper", "CRYPT-SUBDEV-LUKS2-x", "sda1")
	dev("loop", "", "loop")
	for name, want := range map[string]bool{
		"sda": false, "sda1": false, "luks": true, "plain": true, "lvm-on-luks": true, "lvm-on-disk": false,
		"raid-half": false, "raid-whole": true, "verity": false, "verity-on-luks": true, "integrity": false,
		"helper": false, "gone": false,
	} {
		if got, err := deviceEncrypted(filepath.Join(sys, name), 10); got != want || err != nil {
			t.Errorf("%s: %v (%v), want %v", name, got, err, want)
		}
	}
	if got, err := deviceEncrypted(filepath.Join(sys, "loop"), 10); got || err == nil {
		t.Errorf("devices in a ring: %v, %v; want an error", got, err)
	}
}

func TestPathIsEncryptedNoDevice(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(dir, "missing"), link, "/proc/self/status"} {
		if got, err := PathIsEncrypted(p); got || err == nil {
			t.Errorf("%s: %v, %v; want no, and why", p, got, err)
		}
	}
}

// The device of a real path is looked up in sysfs by its number.
func TestPathIsEncryptedLooksUpDevice(t *testing.T) {
	dir := t.TempDir()
	var st unix.Stat_t
	if err := unix.Stat(dir, &st); err != nil {
		t.Fatal(err)
	}
	if unix.Major(st.Dev) == 0 {
		t.Skip("the test directory is on no block device of its own number (tmpfs, overlay, btrfs)")
	}
	rec := fmt.Sprintf("%d:%d", unix.Major(st.Dev), unix.Minor(st.Dev))
	sys := t.TempDir()
	if err := os.MkdirAll(filepath.Join(sys, rec, "dm"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sys, rec, "dm", "uuid"), []byte("CRYPT-LUKS1-x"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := sysDevBlock
	sysDevBlock = sys
	t.Cleanup(func() { sysDevBlock = old })
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{dir, file} {
		if got, err := PathIsEncrypted(p); !got || err != nil {
			t.Errorf("%s: %v, %v; want encrypted", p, got, err)
		}
	}
}
