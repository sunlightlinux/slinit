package main

import (
	"os"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"golang.org/x/sys/unix"
)

// TestChownSameOwnerKeepsSetuid: chown(2) on a regular file clears its
// setuid and setgid bits (and its file capabilities) even when the
// owner does not change. A z or Z line naming the owner a file already
// has, with no mode ("z /usr/bin/x - root root"), chowned anyway and
// left the binary without its setuid bit. systemd-tmpfiles' fd_set_perms
// chowns only when the owner or group differs.
func TestChownSameOwnerKeepsSetuid(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	enterJail(t)
	p := "/helper"
	os.WriteFile(p, nil, 0o755)
	if err := unix.Chown(p, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.Chmod(p, 0o4755); err != nil {
		t.Fatal(err)
	}
	e, err := parseLine("z " + p + " - 0 0 -")
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	unix.Stat(p, &st)
	if st.Mode&0o7777 != 0o4755 {
		t.Errorf("mode %o after a z naming the owner it has, want 4755 kept", st.Mode&0o7777)
	}
}

// TestChownChmodNoWiderWindow: changing owner and mode together, systemd
// first narrows the mode to the bits the old and the new mode share, so
// at no moment does the file belong to the new owner or group with the
// old, wider bits. slinit-tmpfiles chowned first: a 0660 root:1 file
// made "z 0600 2 2" was 0660 2:2 until the chmod, readable and writable
// by group 2, which could open it and keep the descriptor.
func TestChownChmodNoWiderWindow(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	enterJail(t)
	p := "/secret"
	os.WriteFile(p, nil, 0o660)
	unix.Chmod(p, 0o660)
	if err := unix.Chown(p, 0, 1); err != nil {
		t.Fatal(err)
	}
	var during uint32
	afterChownHook = func() {
		var st unix.Stat_t
		unix.Stat(p, &st)
		during = st.Mode & 0o7777
	}
	defer func() { afterChownHook = nil }()
	e, err := parseLine("z " + p + " 0600 2 2 -")
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	if during&^(0o600&0o660) != 0 {
		t.Errorf("mode %o right after the chown to 2:2, want no more than %o", during, 0o600&0o660)
	}
	var st unix.Stat_t
	unix.Stat(p, &st)
	if st.Mode&0o7777 != 0o600 || st.Uid != 2 || st.Gid != 2 {
		t.Errorf("ended %o %d:%d, want 600 2:2", st.Mode&0o7777, st.Uid, st.Gid)
	}
}

// TestDirChownChmodNoWiderWindow: the same window for d on an existing
// directory: 0770 root:1 made "d 0700 2 2" was 0770 2:2 until the chmod,
// so group 2 could create entries in it meanwhile.
func TestDirChownChmodNoWiderWindow(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	enterJail(t)
	p := "/dir"
	os.Mkdir(p, 0o770)
	unix.Chmod(p, 0o770)
	if err := unix.Chown(p, 0, 1); err != nil {
		t.Fatal(err)
	}
	var during uint32
	afterChownHook = func() {
		var st unix.Stat_t
		unix.Stat(p, &st)
		during = st.Mode & 0o7777
	}
	defer func() { afterChownHook = nil }()
	e, err := parseLine("d " + p + " 0700 2 2 -")
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	unix.Stat(p, &st)
	if st.Mode&0o7777 != 0o700 || st.Uid != 2 || st.Gid != 2 {
		t.Errorf("ended %o %d:%d, want 700 2:2", st.Mode&0o7777, st.Uid, st.Gid)
	}
	if during == 0 {
		t.Fatal("the chown hook did not run")
	}
	if during&^(0o700&0o770) != 0 {
		t.Errorf("mode %o right after the chown to 2:2, want no more than %o", during, 0o700&0o770)
	}
}

// TestOwnerChangeDropsSetuidWithoutMode: a deliberate difference from
// systemd. When a line changes a file's owner and names no mode,
// systemd sets the old mode again after the chown, so a setuid file
// stays setuid under its new owner: "Z /var/lib/app - svc svc" over a
// tree where another user dropped a 4755 shell made it setuid svc. The
// setuid and setgid bits are dropped then (not on a directory); a line
// that names the mode keeps what it names, and a line that leaves the
// owner as it is keeps the bits (TestChownSameOwnerKeepsSetuid).
func TestOwnerChangeDropsSetuidWithoutMode(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	enterJail(t)
	for _, tc := range []struct {
		line string
		want uint32
	}{
		{"Z /a - 7 7 -", 0o755},
		{"z /b 4755 7 7 -", 0o4755},
		{"z /c - - 7 -", 0o755},
	} {
		e, err := parseLine(tc.line)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(e.path, nil, 0o755)
		unix.Chown(e.path, 5, 5)
		unix.Chmod(e.path, 0o6755&^0o2000|0o4000)
		if err := apply(e); err != nil {
			t.Fatalf("%s: %v", tc.line, err)
		}
		var st unix.Stat_t
		unix.Stat(e.path, &st)
		if st.Mode&0o7777 != tc.want || st.Gid != 7 {
			t.Errorf("%s on a 4755 5:5 file: %o %d:%d, want %o, group 7", tc.line, st.Mode&0o7777, st.Uid, st.Gid, tc.want)
		}
	}
	// A directory keeps its setgid bit (inheritance), owner change or not.
	os.Mkdir("/dir", 0o755)
	unix.Chmod("/dir", 0o2775)
	e, _ := parseLine("z /dir - 7 7 -")
	if err := apply(e); err != nil {
		t.Fatal(err)
	}
	var st unix.Stat_t
	unix.Stat("/dir", &st)
	if st.Mode&0o7777 != 0o2775 {
		t.Errorf("directory: %o, want 2775 kept", st.Mode&0o7777)
	}
}

// TestFileChownChmodNoWiderWindow: F (and f+) on an existing file set
// the owner and mode itself, chown first: a 0660 0:1 file under
// "F /x 0600 2 2" was 0660 2:2 between the calls. It now takes the same
// narrowed path as z.
func TestFileChownChmodNoWiderWindow(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	enterJail(t)
	for _, line := range []string{"F /x 0600 2 2 -", "f+ /y 0600 2 2 -"} {
		e, err := parseLine(line)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(e.path, []byte("old"), 0o660)
		unix.Chmod(e.path, 0o660)
		unix.Chown(e.path, 0, 1)
		var during uint32
		afterChownHook = func() {
			var st unix.Stat_t
			unix.Stat(e.path, &st)
			during = st.Mode & 0o7777
		}
		err = apply(e)
		afterChownHook = nil
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		var st unix.Stat_t
		unix.Stat(e.path, &st)
		if st.Mode&0o7777 != 0o600 || st.Uid != 2 || st.Gid != 2 || st.Size != 0 {
			t.Errorf("%s: ended %o %d:%d size %d, want 600 2:2 empty", line, st.Mode&0o7777, st.Uid, st.Gid, st.Size)
		}
		if during == 0 {
			t.Errorf("%s: the owner was not set through chownChmodNew", line)
		} else if during&^0o600 != 0 {
			t.Errorf("%s: mode %o right after the chown, want no more than 600", line, during)
		}
	}
}

// TestNoChownForTheOwnerThere: chownChmodNew chowns only what differs.
// Counted through the hook that runs after each chown: a z, d or F
// naming the owner an inode already has makes none (a chown there would
// clear setuid, setgid and file capabilities), one naming another owner
// makes one.
func TestNoChownForTheOwnerThere(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	enterJail(t)
	os.WriteFile("/f", nil, 0o644)
	os.Mkdir("/d", 0o755)
	os.WriteFile("/F", nil, 0o644)
	unix.Chown("/F", 3, 3)
	chowns := 0
	afterChownHook = func() { chowns++ }
	defer func() { afterChownHook = nil }()
	for _, tc := range []struct {
		line string
		want int
	}{
		{"z /f 0600 0 0 -", 0},
		{"d /d 0700 0 0 -", 0},
		{"F /F 0600 3 3 -", 0},
		{"z /f - 0 4 -", 1},
	} {
		chowns = 0
		e, err := parseLine(tc.line)
		if err != nil {
			t.Fatal(err)
		}
		if err := apply(e); err != nil {
			t.Fatalf("%s: %v", tc.line, err)
		}
		if chowns != tc.want {
			t.Errorf("%s: %d chowns, want %d", tc.line, chowns, tc.want)
		}
	}
}
