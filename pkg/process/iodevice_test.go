package process

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// A partition resolves to its disk through sysfs; a disk, or anything
// sysfs does not call a partition, to itself.
func TestWholeDisk(t *testing.T) {
	root := t.TempDir()
	disk := filepath.Join(root, "devices", "sda")
	part := filepath.Join(disk, "sda1")
	os.MkdirAll(part, 0o755)
	os.WriteFile(filepath.Join(disk, "dev"), []byte("8:0\n"), 0o644)
	os.WriteFile(filepath.Join(part, "dev"), []byte("8:1\n"), 0o644)
	os.WriteFile(filepath.Join(part, "partition"), []byte("1\n"), 0o644)
	links := filepath.Join(root, "block")
	os.MkdirAll(links, 0o755)
	os.Symlink(disk, filepath.Join(links, "8:0"))
	os.Symlink(part, filepath.Join(links, "8:1"))
	old := sysDevBlock
	sysDevBlock = links
	t.Cleanup(func() { sysDevBlock = old })

	for in, want := range map[[2]uint32]string{{8, 1}: "8:0", {8, 0}: "8:0", {9, 7}: "9:7"} {
		if got := wholeDisk(in[0], in[1]); got != want {
			t.Errorf("wholeDisk(%d:%d) = %s, want %s", in[0], in[1], got, want)
		}
	}
}

// A MAJ:MIN is taken as it is; a file names the device its file system
// is on; a file system with no block device behind it is refused.
func TestResolveIODevice(t *testing.T) {
	if got, err := resolveIODevice("253:4"); err != nil || got != "253:4" {
		t.Errorf("MAJ:MIN: %q %v", got, err)
	}
	if _, err := resolveIODevice("/nonexistent/x"); err == nil {
		t.Error("a missing path resolved")
	}
	var st unix.Stat_t
	if err := unix.Stat("/proc/self", &st); err == nil && unix.Major(st.Dev) == 0 {
		if _, err := resolveIODevice("/proc/self"); err == nil || !strings.Contains(err.Error(), "not on a block device") {
			t.Errorf("procfs: %v", err)
		}
	}
	// The test's own directory: whatever device it is on, as sysfs sees it.
	dir := t.TempDir()
	if err := unix.Stat(dir, &st); err == nil && unix.Major(st.Dev) != 0 {
		got, err := resolveIODevice(dir)
		if err != nil || got != wholeDisk(unix.Major(st.Dev), unix.Minor(st.Dev)) {
			t.Errorf("%s: %q %v", dir, got, err)
		}
	}
}

// The device line is written as "MAJ:MIN VALUE"; one that cannot be
// resolved is left out and reported, and the other settings still land.
func TestApplyCgroupSettingsResolvesDevices(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cg := filepath.Join(root, "svc")
	err := applyCgroupSettings(cg, []CgroupSetting{
		{File: "io.max", Value: "rbps=1000000", Device: "8:16"},
		{File: "io.weight", Value: "200", Device: "/nonexistent/disk"},
		{File: "pids.max", Value: "10"},
	}, CgroupLevels{})
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/disk") {
		t.Errorf("unresolvable device not reported: %v", err)
	}
	read := func(f string) string { // written 0200, as cgroup files are
		os.Chmod(filepath.Join(cg, f), 0o644)
		b, _ := os.ReadFile(filepath.Join(cg, f))
		return string(b)
	}
	if got := read("io.max"); got != "8:16 rbps=1000000" {
		t.Errorf("io.max = %q", got)
	}
	if got := read("io.weight"); got != "" {
		t.Errorf("io.weight written for an unresolvable device: %q", got)
	}
	if got := read("pids.max"); got != "10" {
		t.Errorf("pids.max = %q", got)
	}
}

// set-property's writer: into an existing cgroup only, the device
// resolved, and a file name that leaves the directory refused.
func TestWriteCgroupSetting(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cg := filepath.Join(root, "svc")
	if err := WriteCgroupSetting(cg, CgroupSetting{File: "memory.max", Value: "1"}); err == nil {
		t.Error("wrote into a cgroup that does not exist")
	}
	os.MkdirAll(cg, 0o755)
	if err := WriteCgroupSetting(cg, CgroupSetting{File: "io.max", Value: "wbps=5", Device: "8:0"}); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(cg, "io.max"), 0o644)
	if b, _ := os.ReadFile(filepath.Join(cg, "io.max")); string(b) != "8:0 wbps=5" {
		t.Errorf("io.max = %q", b)
	}
	if err := WriteCgroupSetting(cg, CgroupSetting{File: "../escape", Value: "1"}); err == nil {
		t.Error("a file name leaving the cgroup was accepted")
	}
	if err := WriteCgroupSetting("/etc", CgroupSetting{File: "x", Value: "1"}); err == nil {
		t.Error("a path outside the cgroup root was accepted")
	}
}

// A setting whose controller the cgroup does not have names the controller:
// the kernel says only that the file cannot be made.
func TestWriteCgroupSettingNamesTheController(t *testing.T) {
	root := t.TempDir()
	withCgroupRoot(t, root)
	cg := filepath.Join(root, "svc")
	// Directories, so that the writes fail for root as well.
	for _, f := range []string{"memory.max", "cpu.max"} {
		if err := os.MkdirAll(filepath.Join(cg, f), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cg, "cgroup.controllers"), []byte("cpu pids\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const why = "controller is not enabled"
	if err := WriteCgroupSetting(cg, CgroupSetting{File: "memory.max", Value: "1"}); err == nil || !strings.Contains(err.Error(), "the memory "+why) {
		t.Errorf("memory.max: %v, want the missing controller named", err)
	}
	if err := WriteCgroupSetting(cg, CgroupSetting{File: "cpu.max", Value: "1"}); err == nil || strings.Contains(err.Error(), why) {
		t.Errorf("cpu.max: %v, want an error that does not blame the controller", err)
	}
}

// A dm device (LUKS on a partition, or LVM) is followed to the disk its
// slaves are on; slaves on two disks leave the dm device as it is.
func TestOriginating(t *testing.T) {
	root := t.TempDir()
	mk := func(rel, dev string, partition bool) string {
		d := filepath.Join(root, "devices", rel)
		os.MkdirAll(d, 0o755)
		os.WriteFile(filepath.Join(d, "dev"), []byte(dev+"\n"), 0o644)
		if partition {
			os.WriteFile(filepath.Join(d, "partition"), []byte("1\n"), 0o644)
		}
		return d
	}
	sda := mk("sda", "8:0", false)
	sda2 := mk("sda/sda2", "8:2", true)
	sdb := mk("sdb", "8:16", false)
	dm0 := mk("dm-0", "253:0", false) // LUKS on sda2
	dm1 := mk("dm-1", "253:1", false) // LVM on dm-0
	dm2 := mk("dm-2", "253:2", false) // across sda2 and sdb
	links := filepath.Join(root, "block")
	os.MkdirAll(links, 0o755)
	for dev, d := range map[string]string{"8:0": sda, "8:2": sda2, "8:16": sdb, "253:0": dm0, "253:1": dm1, "253:2": dm2} {
		os.Symlink(d, filepath.Join(links, dev))
	}
	slave := func(dm, target string) {
		os.MkdirAll(filepath.Join(dm, "slaves"), 0o755)
		os.Symlink(target, filepath.Join(dm, "slaves", filepath.Base(target)))
	}
	slave(dm0, sda2)
	slave(dm1, dm0)
	slave(dm2, sda2)
	slave(dm2, sdb)
	old := sysDevBlock
	sysDevBlock = links
	t.Cleanup(func() { sysDevBlock = old })

	for in, want := range map[[2]uint32]string{{253, 0}: "8:0", {253, 1}: "8:0", {253, 2}: "253:2", {8, 2}: "8:0"} {
		m, n := originating(in[0], in[1], 0)
		if got := wholeDisk(m, n); got != want {
			t.Errorf("%d:%d -> %s, want %s", in[0], in[1], got, want)
		}
	}
}

func TestUnescapeOctal(t *testing.T) {
	if got := unescapeOctal(`/mnt/a\040b`); got != "/mnt/a b" {
		t.Errorf("got %q", got)
	}
	if got := unescapeOctal(`/x\04`); got != `/x\04` {
		t.Errorf("short escape: %q", got)
	}
}

// systemd's BFQ_WEIGHT values.
func TestBFQWeight(t *testing.T) {
	for in, want := range map[uint64]uint64{1: 1, 50: 50, 100: 100, 1000: 181, 10000: 1000} {
		if got := bfqWeight(in); got != want {
			t.Errorf("bfqWeight(%d) = %d, want %d", in, got, want)
		}
	}
}

func TestMountOf(t *testing.T) {
	const table = "21 1 0:20 / / rw - btrfs /dev/sda1 rw\n22 21 0:21 / /nb\u00a0sp rw - tmpfs t rw\n" +
		"23 21 0:22 /@d /d\\040a rw - btrfs /dev/sdb1 rw\n"
	for path, want := range map[string][2]string{
		"/nb/x": {"btrfs", "/dev/sda1"}, "/nb\u00a0sp/x": {"tmpfs", "t"}, "/d a": {"btrfs", "/dev/sdb1"},
	} {
		if fstype, source := mountOf(table, path); fstype != want[0] || source != want[1] {
			t.Errorf("%q: %s %s, want %v", path, fstype, source, want)
		}
	}
}
