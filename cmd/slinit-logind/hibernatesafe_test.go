package main

import (
	"os"
	"path/filepath"
	"testing"
)

// Hibernation needs a swap to write the image to and a resume device to
// find it on at the next boot; without them it is "na", as systemd's
// hibernation_is_safe has it. The kernel lists "disk" either way, so
// CanHibernate said yes on a machine with no swap, and one with no
// resume device would have hibernated and booted afresh, losing the
// session.
func TestHibernationNeedsSwapAndResume(t *testing.T) {
	prevSwaps, prevResume, prevDisk := procSwapsPath, powerResumePath, powerDiskPath
	t.Cleanup(func() { procSwapsPath, powerResumePath, powerDiskPath = prevSwaps, prevResume, prevDisk })
	// Its own: a hibernation in another test writes its mode over the list.
	powerDiskPath = filepath.Join(t.TempDir(), "disk")
	if err := os.WriteFile(powerDiskPath, []byte("[platform] shutdown reboot suspend\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, swaps, resume, want string
	}{
		{"partition", "/dev/sda2 partition 8388604 0 -2\n", "8:2\n", "yes"},
		{"file", "/swap/file file 8388604 0 -2\n", "259:1\n", "yes"},
		{"zram and a partition", "/dev/zram0 partition 100 0 100\n/dev/sda2 partition 100 0 -2\n", "8:2\n", "yes"},
		{"no swap", "", "8:2\n", "na"},
		{"zram only", "/dev/zram0 partition 8388604 0 100\n", "8:2\n", "na"},
		{"deleted file", "/swap/file\\040(deleted) file 8388604 0 -2\n", "8:2\n", "na"},
		{"no resume device", "/dev/sda2 partition 8388604 0 -2\n", "0:0\n", "na"},
	} {
		dir := t.TempDir()
		procSwapsPath, powerResumePath = filepath.Join(dir, "swaps"), filepath.Join(dir, "resume")
		if os.WriteFile(procSwapsPath, []byte(swapsHeader+c.swaps), 0o644) != nil ||
			os.WriteFile(powerResumePath, []byte(c.resume), 0o644) != nil {
			t.Fatal("cannot write the stand-ins")
		}
		m := usersBus(t)
		for name, can := range map[string]func() string{
			"CanHibernate":   func() string { s, _ := m.CanHibernate(root); return s },
			"CanHybridSleep": func() string { s, _ := m.CanHybridSleep(root); return s },
		} {
			if got := can(); got != c.want {
				t.Errorf("%s: %s = %q, want %q", c.name, name, got, c.want)
			}
		}
		if got, _ := m.CanSuspend(root); got != "yes" {
			t.Errorf("%s: CanSuspend = %q, want yes", c.name, got)
		}
	}
}
