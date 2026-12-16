package main

import (
	"errors"
	"os"
	"testing"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"golang.org/x/sys/unix"
)

// TestOwnerAndModeWithoutProc: image builds and package scripts run
// slinit-tmpfiles in a chroot that often has no /proc. Setting an owner
// or mode went through /proc/self/fd/N for d (since chownChmodNew took
// it over) and failed there: "d /x 1777 - -" left 0755 and
// "d /y 0750 5 5" root's. Owner and mode now go to the descriptor
// itself (fchownat and fchmodat2 with AT_EMPTY_PATH, fchmod), as
// systemd's fd_set_perms, /proc only as a last resort.
func TestOwnerAndModeWithoutProc(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	jail := t.TempDir()
	if err := unix.Chroot(jail); err != nil {
		t.Fatalf("chroot: %v", err)
	}
	os.Chdir("/")
	if _, err := os.Stat("/proc/self"); err == nil {
		t.Fatal("/proc is there")
	}
	os.WriteFile("/f", nil, 0o644)
	os.WriteFile("/g", nil, 0o644)
	for _, tc := range []struct {
		line string
		mode uint32
		uid  uint32
	}{
		{"d /x 1777 - -", 0o1777, 0},
		{"d /y 0750 5 5", 0o750, 5},
		{"z /f 0600 6 6", 0o600, 6},
		{"Z /g 0640 - -", 0o640, 0},
	} {
		e, err := parseLine(tc.line)
		if err != nil {
			t.Fatal(err)
		}
		if err := apply(e); err != nil {
			t.Errorf("%s: %v", tc.line, err)
		}
		var st unix.Stat_t
		unix.Stat(e.path, &st)
		if st.Mode&0o7777 != tc.mode || st.Uid != tc.uid {
			t.Errorf("%s: %o uid %d, want %o uid %d", tc.line, st.Mode&0o7777, st.Uid, tc.mode, tc.uid)
		}
	}
}

// TestNoProcReportsInsteadOfSkipping: what is set through
// /proc/self/fd/N (ACLs, xattrs, file capabilities, attribute flags)
// cannot work in a chroot without /proc. The line must fail with an
// error, not report success or a quiet skip, so a build that relied on
// it does not ship an image without the attribute.
func TestNoProcReportsInsteadOfSkipping(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true, Mount: true}) {
		return
	}
	if !nstest.Inside() {
		t.Skip("chroots, only inside a namespace of the test's own")
	}
	jail := t.TempDir()
	if err := unix.Chroot(jail); err != nil {
		t.Fatalf("chroot: %v", err)
	}
	os.Chdir("/")
	if _, err := os.Stat("/proc/self"); err == nil {
		t.Fatal("/proc is there")
	}
	os.WriteFile("/f", nil, 0o644)
	for _, line := range []string{
		"a /f - - - - u:1000:r--",
		"t /f - - - - user.x=1",
		"h /f - - - - +i",
		"a+ /f - - - - u:1000:r--",
	} {
		e, err := parseLine(line)
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		err = apply(e)
		if err == nil {
			t.Errorf("%s: reported success without /proc", line)
			continue
		}
		var skip errSkipped
		if errors.As(err, &skip) {
			t.Errorf("%s: skipped quietly: %v", line, err)
		}
	}
}
