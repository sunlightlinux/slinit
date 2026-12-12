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
