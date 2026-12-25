package mounts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/fstab"
)

func TestLookupNetdev(t *testing.T) {
	entries, err := fstab.Parse(strings.NewReader(
		"/dev/sda1 / ext4 defaults 0 1\n" +
			"//srv/nfs /mnt/nfs nfs _netdev,ro 0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := LookupNetdev(entries, "/"); got != NetdevNo {
		t.Errorf("/ = %d, want NetdevNo", got)
	}
	if got := LookupNetdev(entries, "/mnt/nfs"); got != NetdevYes {
		t.Errorf("/mnt/nfs = %d, want NetdevYes", got)
	}
	if got := LookupNetdev(entries, "/nope"); got != NetdevUnknown {
		t.Errorf("/nope = %d, want NetdevUnknown", got)
	}
}

// TestReadAndIsMountedViaFixture points DefaultPath at a fixture so
// the test doesn't rely on the environment.
func TestReadAndIsMountedViaFixture(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "mounts")
	fixture := "/dev/sda1 / ext4 rw,relatime 0 0\n" +
		"proc /proc proc rw 0 0\n" +
		"tmpfs /tmp tmpfs rw,mode=1777 0 0\n"
	if err := os.WriteFile(path, []byte(fixture), 0644); err != nil {
		t.Fatal(err)
	}
	saved := DefaultPath
	DefaultPath = path
	t.Cleanup(func() { DefaultPath = saved })

	entries, err := Read()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Errorf("len=%d, want 3", len(entries))
	}
	for _, want := range []string{"/", "/proc", "/tmp"} {
		ok, err := IsMounted(want)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Errorf("IsMounted(%q) = false", want)
		}
	}
	if ok, _ := IsMounted("/nope"); ok {
		t.Errorf("IsMounted(/nope) = true")
	}
}

// _netdev is an option, matched whole: a substring search (OpenRC's
// strstr) also took x-foo_netdevice and comment=no_netdev_here for it.
func TestLookupNetdevMatchesTheOptionNotASubstring(t *testing.T) {
	entries := []fstab.Entry{
		{File: "/a", MntOps: "rw,x-foo_netdevice"},
		{File: "/b", MntOps: "rw,comment=no_netdev_here"},
		{File: "/c", MntOps: "rw, _netdev ,noatime"},
		{File: "/d", MntOps: "_netdev"},
	}
	for path, want := range map[string]NetdevStatus{
		"/a": NetdevNo, "/b": NetdevNo, "/c": NetdevYes, "/d": NetdevYes, "/e": NetdevUnknown,
	} {
		if got := LookupNetdev(entries, path); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
}

// The kernel writes nothing for an empty source, and does not escape white
// space other than space, tab and newline in a name.
func TestReadFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mounts")
	if err := os.WriteFile(path, []byte(" /mnt/empty tmpfs rw 0 0\nt /mnt/no\u00a0break tmpfs rw 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	saved := DefaultPath
	DefaultPath = path
	t.Cleanup(func() { DefaultPath = saved })
	for _, p := range []string{"/mnt/empty", "/mnt/no\u00a0break"} {
		if ok, err := IsMounted(p); !ok || err != nil {
			t.Errorf("%q: %v, %v", p, ok, err)
		}
	}
}

// The kernel's spelling of a mount point need not be that of fstab.
func TestLookupNetdevOtherSpellings(t *testing.T) {
	for _, file := range []string{"/mnt/nfs", "/mnt/nfs/", "/mnt//nfs", "/mnt/./nfs/"} {
		entries := []fstab.Entry{{File: "none", MntOps: "sw"}, {File: "/", MntOps: "defaults"}, {File: file, MntOps: "_netdev"}}
		for path, want := range map[string]NetdevStatus{
			"/mnt/nfs": NetdevYes, "/mnt/nfs/": NetdevYes, "/": NetdevNo, "/mnt": NetdevUnknown, "/mnt/nfs2": NetdevUnknown,
		} {
			if got := LookupNetdev(entries, path); got != want {
				t.Errorf("fstab %s, %s: %v, want %v", file, path, got, want)
			}
		}
	}
}
