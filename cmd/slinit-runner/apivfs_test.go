package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// A mount point in the jail that is a symbolic link is refused before
// anything is mounted: a service's user who can write the jail must not
// get a mount made on a host directory.
func TestMountAPIVFSRefusesALink(t *testing.T) {
	if !inMountNS(t, "", false) {
		return
	}
	// unshare acts on this thread; keep the test on it.
	runtime.LockOSThread()
	base := os.Getenv("SLINIT_TEST_MOUNTNS")
	jail := filepath.Join(base, "jail")
	target := filepath.Join(base, "target")
	for _, d := range []string{jail, target} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(jail, "proc")); err != nil {
		t.Fatal(err)
	}
	err := mountAPIVFS(jail)
	if err == nil || !strings.Contains(err.Error(), "symbolic link is refused") {
		t.Fatalf("mountAPIVFS = %v, want the link refused", err)
	}
	var st, pst unix.Stat_t
	if unix.Stat(target, &st) == nil && unix.Stat(base, &pst) == nil && st.Dev != pst.Dev {
		t.Errorf("something was mounted on %s", target)
	}
}

// The API file systems land in the jail: a procfs, the host's /dev and
// /sys, an empty tmpfs /run.
func TestMountAPIVFSMounts(t *testing.T) {
	if !inMountNS(t, "", false) {
		return
	}
	// unshare acts on this thread; keep the test on it.
	runtime.LockOSThread()
	jail := filepath.Join(os.Getenv("SLINIT_TEST_MOUNTNS"), "jail")
	if err := os.MkdirAll(jail, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := mountAPIVFS(jail); err != nil {
		if errors.Is(err, unix.EPERM) && strings.Contains(err.Error(), "mount proc") {
			t.Skip("procfs cannot be mounted in this user namespace (no PID namespace of its own)")
		}
		t.Fatal(err)
	}
	for name, magic := range map[string]int64{"proc": unix.PROC_SUPER_MAGIC, "sys": unix.SYSFS_MAGIC, "run": unix.TMPFS_MAGIC} {
		var fs unix.Statfs_t
		if err := unix.Statfs(filepath.Join(jail, name), &fs); err != nil || fs.Type != magic {
			t.Errorf("%s: %v, type %x, want %x", name, err, fs.Type, magic)
		}
	}
	if fi, err := os.Stat(filepath.Join(jail, "dev/null")); err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		t.Errorf("dev/null: %v %v", fi, err)
	}
	if ents, _ := os.ReadDir(filepath.Join(jail, "run")); len(ents) != 0 {
		t.Errorf("/run in the jail is not empty: %v", ents)
	}
}

// A private /tmp keeps every access time, as the host's tmp.mount and
// systemd's private one do, with nosuid and nodev.
func TestPrivateTmpfsFlags(t *testing.T) {
	if !inMountNS(t, "", false) {
		return
	}
	// unshare acts on this thread; keep the test on it.
	runtime.LockOSThread()
	dir := filepath.Join(os.Getenv("SLINIT_TEST_MOUNTNS"), "tmp")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := mountPrivateTmpfs(dir); err != nil {
		t.Fatal(err)
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil || fs.Type != unix.TMPFS_MAGIC {
		t.Fatalf("no tmpfs: %v, type %x", err, fs.Type)
	}
	const want = unix.ST_NOSUID | unix.ST_NODEV
	if got := fs.Flags & (want | unix.ST_NOATIME | unix.ST_RELATIME); got != want {
		t.Errorf("mount flags %#x, want %#x", got, want)
	}
}
