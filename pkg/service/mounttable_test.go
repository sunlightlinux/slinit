package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
)

// Whether a path is a mount point is asked in PID 1, for a *-mounts-for
// or *-path-is-mount-point of a service being started. The answer must
// not depend on the file system mounted there: with a server that is
// gone, slinit hung with it. A FUSE file system nobody serves stands in
// for one: it answers no request.
func TestMountPointOfAFileSystemThatDoesNotAnswer(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("mounts only in a user namespace of its own")
	}
	dir := t.TempDir()
	mp := filepath.Join(dir, "my share")
	if err := os.Mkdir(mp, 0o755); err != nil {
		t.Fatal(err)
	}
	dev, err := unix.Open("/dev/fuse", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Skipf("no FUSE here: %v", err)
	}
	// Closing the last descriptor ends the connection: whatever still
	// waits for an answer gets an error, and the test can end.
	defer unix.Close(dev)
	if err := unix.Mount("gone", mp, "fuse", 0, fmt.Sprintf("fd=%d,rootmode=40000,user_id=0,group_id=0", dev)); err != nil {
		t.Skipf("cannot mount FUSE here: %v", err)
	}
	defer unix.Unmount(mp, unix.MNT_DETACH)

	tab := filepath.Join(dir, "fstab")
	line := "srv:/x " + strings.ReplaceAll(mp, " ", `\040`) + " nfs defaults 0 0\n"
	if err := os.WriteFile(tab, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		what string
		ok   bool
		why  string
	}
	answers := make(chan answer, 2)
	go func() {
		ok, why := pathIsMountPoint(mp + "/")
		answers <- answer{"path-is-mount-point", ok, why}
		ok, why = checkMountsFor(mp+"/data", tab, pathIsMountPoint)
		answers <- answer{"mounts-for", ok, why}
	}()
	for range 2 {
		select {
		case a := <-answers:
			if !a.ok {
				t.Errorf("%s: %s", a.what, a.why)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("waits for a file system that does not answer")
		}
	}
}

func TestInMountTable(t *testing.T) {
	old := mountTablePath
	defer func() { mountTablePath = old }()
	mountTablePath = filepath.Join(t.TempDir(), "mountinfo")
	const table = `21 1 8:1 / / rw - ext4 /dev/sda1 rw
22 21 0:5 / /proc rw shared:5 - proc proc rw
23 21 8:2 / /srv rw - ext4 /dev/sda2 rw
24 23 8:3 / /srv/data rw - ext4 /dev/sda3 rw
25 21 8:4 / /mnt/my\040disk rw - ext4 /dev/sda4 rw
26 21 8:5 / /a/b rw - ext4 /dev/sda5 rw
27 21 8:6 / /a rw - ext4 /dev/sda6 rw
28 23 8:7 / /srv rw - ext4 /dev/sda7 rw
29 28 8:8 / /srv/www rw - ext4 /dev/sda8 rw
30 21 8:9 / /twice rw - ext4 /dev/sda9 rw
31 30 8:9 / /twice rw - ext4 /dev/sda9 rw
`
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(mountTablePath, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(table)
	for path, want := range map[string]bool{
		"/": true, "/proc": true, "/proc/sys": false, "/mnt/my disk": true, "/mnt": false,
		"/a": true, "/a/b": false, // covered by the later mount on /a
		"/srv": true, "/srv/www": true, "/srv/data": false, // on the covered /srv
		"/twice": true, "/srv/w": false, "/srvx": false,
	} {
		if got := inMountTable(path); got != want {
			t.Errorf("%s: %v, want %v", path, got, want)
		}
	}
	// A name with white space that is not escaped is one name.
	write("21 1 8:1 / / rw - ext4 /dev/sda1 rw\n22 21 0:5 / /nb\u00a0sp rw - tmpfs t rw\n" +
		"23 21 0:6 /x\r/dir /real rw - tmpfs t rw\n")
	for path, want := range map[string]bool{
		"/nb": false, "/nb\u00a0sp": true, "/real": true, "/dir": false,
	} {
		if got := inMountTable(path); got != want {
			t.Errorf("%q: %v, want %v", path, got, want)
		}
	}
	// ".." after a link: /tmp/x/l/../proc is not /tmp/x/proc.
	d := t.TempDir()
	if err := os.MkdirAll(d+"/real/sub", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real/sub", d+"/l"); err != nil {
		t.Fatal(err)
	}
	write("21 1 8:1 / / rw - ext4 /dev/sda1 rw\n22 21 0:5 / " + d + "/mp rw - tmpfs t rw\n")
	if !inMountTable(d + "/mp") {
		t.Error("not found in the table")
	}
	if got, _ := pathIsMountPoint(d + "/l/../mp"); got {
		t.Error("a path through a link and .. was answered by its text")
	}
	// A chroot into a plain directory lists no mount at its root.
	write("22 21 0:5 / /proc rw - proc proc rw\n")
	if inMountTable("/proc") || inMountTable("/") {
		t.Error("answered from a table without the root mount")
	}
	os.Remove(mountTablePath)
	if inMountTable("/proc") {
		t.Error("answered without a table")
	}
}
