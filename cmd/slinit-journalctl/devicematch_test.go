package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A device node matches what the kernel logged for the device and those it
// is on, in this boot; it was refused.
func TestDeviceMatches(t *testing.T) {
	oldSys, oldBoot := sysfsRoot, currentBootIDPath
	defer func() { sysfsRoot, currentBootIDPath = oldSys, oldBoot }()
	sysfsRoot = t.TempDir()
	currentBootIDPath = filepath.Join(sysfsRoot, "boot-id")
	if err := os.WriteFile(currentBootIDPath, []byte(testBoot1+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dev := func(dir, subsys, num string) {
		t.Helper()
		dir = filepath.Join(sysfsRoot, "devices", dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../class/"+subsys, filepath.Join(dir, "subsystem")); err != nil {
			t.Fatal(err)
		}
		if num != "" {
			if err := os.WriteFile(filepath.Join(dir, "dev"), []byte(num+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	dev("pci0/0000:00:1f.2", "pci", "")
	dev("pci0/0000:00:1f.2/host0/0:0:0:0", "scsi", "")
	dev("pci0/0000:00:1f.2/host0/0:0:0:0/block/cciss!c0d0", "block", "104:0")
	dev("pci0/0000:00:1f.2/host0/0:0:0:0/block/cciss!c0d0/cciss!c0d0p1", "block", "104:1")
	if err := os.MkdirAll(filepath.Join(sysfsRoot, "dev/block"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../devices/pci0/0000:00:1f.2/host0/0:0:0:0/block/cciss!c0d0/cciss!c0d0p1",
		filepath.Join(sysfsRoot, "dev/block/104:1")); err != nil {
		t.Fatal(err)
	}
	got, err := deviceMatches(&deviceNode{path: "/dev/x", block: true, rdev: 104<<8 | 1})
	want := []string{
		"KERNEL_DEVICE=b104:1", "KERNEL_DEVICE=+block:cciss/c0d0p1",
		"KERNEL_DEVICE=+block:cciss/c0d0", "KERNEL_DEVICE=b104:0",
		"KERNEL_DEVICE=+scsi:0:0:0:0", "KERNEL_DEVICE=+pci:0000:00:1f.2",
		"_TRANSPORT=kernel", "_BOOT_ID=" + testBoot1,
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("%q, %v\nwant %q", got, err, want)
	}
	// /dev/null is on every host; here sysfs does not know it.
	if terms, err := pathMatches("/dev/null"); err == nil {
		t.Errorf("a device that sysfs does not have: %q", terms)
	}
}
