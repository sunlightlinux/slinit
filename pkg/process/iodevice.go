package process

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// The per-device io settings (systemd's IOReadBandwidthMax=,
// IODeviceWeight=, IODeviceLatencyTargetSec= ...) name a device by path,
// and the cgroup files want its MAJ:MIN. As systemd does, the path is
// resolved when the setting is written — when the service starts — not
// when the description is loaded: a number fixed at load names whatever
// disk holds it after the next reboot.

var majMinRE = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[0-9]+:[0-9]+$`) })

// sysDevBlock is /sys/dev/block, a variable for the tests.
var sysDevBlock = "/sys/dev/block"

// resolveIODevice is systemd's lookup_block_device: a MAJ:MIN is taken
// as it is; a block device node names itself, any other path the block
// device its file system is on; and a partition is replaced by its whole
// disk, where the io controller keeps its per-device state.
func resolveIODevice(path string) (string, error) {
	if majMinRE().MatchString(path) {
		return path, nil
	}
	var st unix.Stat_t
	if err := unix.Stat(path, &st); err != nil {
		return "", &os.PathError{Op: "stat", Path: path, Err: err}
	}
	dev := st.Dev
	if st.Mode&unix.S_IFMT == unix.S_IFBLK {
		dev = st.Rdev
	}
	maj, min := unix.Major(dev), unix.Minor(dev)
	if maj == 0 {
		// An anonymous device: btrfs gives every subvolume one, and
		// systemd then asks btrfs for the disk behind it; tmpfs and
		// overlayfs have none.
		b, err := btrfsBlockDevice(path)
		if err != nil {
			return "", err
		}
		maj, min = b[0], b[1]
	}
	// LUKS, LVM: the device the dm one is built on, then its disk, as
	// systemd's block_get_originating and block_get_whole_disk.
	maj, min = originating(maj, min, 0)
	return wholeDisk(maj, min), nil
}

// mountinfoPath and sysFsBtrfs are variables for the tests.
var (
	mountinfoPath = "/proc/self/mountinfo"
	sysFsBtrfs    = "/sys/fs/btrfs"
)

// btrfsBlockDevice is the disk under a btrfs file system holding path,
// when it has exactly one, as systemd's btrfs_get_block_device requires:
// the source of the mount path is on, from mountinfo, checked against
// /sys/fs/btrfs/<fsid>/devices.
func btrfsBlockDevice(path string) ([2]uint32, error) {
	none := fmt.Errorf("%s is not on a block device", path)
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return [2]uint32{}, none
	}
	data, err := os.ReadFile(mountinfoPath)
	if err != nil {
		return [2]uint32{}, none
	}
	fstype, source := mountOf(string(data), real)
	if fstype != "btrfs" || !filepath.IsAbs(source) {
		return [2]uint32{}, none
	}
	var st unix.Stat_t
	if err := unix.Stat(source, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFBLK {
		return [2]uint32{}, none
	}
	// One device only: a limit on one disk of several caps only a part.
	// /sys/fs/btrfs/<fsid>/devices lists kernel names (dm-0 for a
	// /dev/mapper source), so the source's own sysfs name is looked up.
	kname := filepath.Base(source)
	if real, err := filepath.EvalSymlinks(filepath.Join(sysDevBlock, fmt.Sprintf("%d:%d", unix.Major(st.Rdev), unix.Minor(st.Rdev)))); err == nil {
		kname = filepath.Base(real)
	}
	if devs, _ := filepath.Glob(filepath.Join(sysFsBtrfs, "*", "devices", kname)); len(devs) == 1 {
		if all, err := os.ReadDir(filepath.Dir(devs[0])); err == nil && len(all) != 1 {
			return [2]uint32{}, fmt.Errorf("the btrfs file system holding %s spans %d devices", path, len(all))
		}
	}
	return [2]uint32{unix.Major(st.Rdev), unix.Minor(st.Rdev)}, nil
}

// mountOf returns the type and the source of the mount that path, with no
// link in it, is on, from the text of a mountinfo file.
func mountOf(mountinfo, path string) (fstype, source string) {
	best := ""
	for _, line := range strings.Split(mountinfo, "\n") {
		f := strings.Split(line, " ") // other white space can be in a name
		sep := -1
		for i := 6; i < len(f); i++ {
			if f[i] == "-" {
				sep = i
				break
			}
		}
		if sep < 0 || sep+2 >= len(f) {
			continue
		}
		mp := unescapeOctal(f[4])
		if (path == mp || mp == "/" || strings.HasPrefix(path, mp+"/")) && len(mp) >= len(best) {
			best, fstype, source = mp, f[sep+1], unescapeOctal(f[sep+2])
		}
	}
	return fstype, source
}

// originating follows a dm device to the one disk all its slaves come
// from; with none, or slaves on different disks, the device itself (as
// systemd ignores block_get_originating failing).
func originating(maj, min uint32, depth int) (uint32, uint32) {
	if depth > 8 {
		return maj, min
	}
	dir := filepath.Join(sysDevBlock, fmt.Sprintf("%d:%d", maj, min), "slaves")
	slaves, err := os.ReadDir(dir)
	if err != nil || len(slaves) == 0 {
		return maj, min
	}
	found := ""
	for _, s := range slaves {
		b, err := os.ReadFile(filepath.Join(dir, s.Name(), "dev"))
		if err != nil {
			return maj, min
		}
		var sm, sn uint32
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d:%d", &sm, &sn); err != nil {
			return maj, min
		}
		om, on := originating(sm, sn, depth+1)
		disk := wholeDisk(om, on)
		if found != "" && found != disk {
			return maj, min // not one disk: systemd's -ENOTUNIQ
		}
		found = disk
	}
	var fm, fn uint32
	if _, err := fmt.Sscanf(found, "%d:%d", &fm, &fn); err != nil {
		return maj, min
	}
	return fm, fn
}

// unescapeOctal reverses mountinfo's \ooo escapes.
func unescapeOctal(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if v, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// wholeDisk is the disk a partition belongs to, from sysfs: a partition's
// directory has a "partition" file and sits in its disk's directory,
// whose "dev" file holds the disk's MAJ:MIN. Anything else is its own.
func wholeDisk(maj, min uint32) string {
	self := fmt.Sprintf("%d:%d", maj, min)
	link := filepath.Join(sysDevBlock, self)
	if _, err := os.Stat(filepath.Join(link, "partition")); err != nil {
		return self
	}
	real, err := filepath.EvalSymlinks(link)
	if err != nil {
		return self
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(real), "dev"))
	if err != nil {
		return self
	}
	if d := strings.TrimSpace(string(b)); majMinRE().MatchString(d) {
		return d
	}
	return self
}

// ioDeviceLine is the line written for a device setting.
func ioDeviceLine(s CgroupSetting) (string, error) {
	dev, err := resolveIODevice(s.Device)
	if err != nil {
		return "", err
	}
	return dev + " " + s.Value, nil
}

// WriteCgroupSetting writes one setting into an existing cgroup now — a
// running service's (slinitctl set-property) — with the checks and the
// device resolution the start applies. The cgroup must exist: a service
// that has none running has nothing to change.
func WriteCgroupSetting(cgroupPath string, s CgroupSetting) error {
	if err := validateCgroupPath(cgroupPath); err != nil {
		return err
	}
	if err := validateCgroupSettingFile(s.File); err != nil {
		return err
	}
	if fi, err := os.Stat(cgroupPath); err != nil || !fi.IsDir() {
		return fmt.Errorf("cgroup %s does not exist (is the service running?)", cgroupPath)
	}
	value := s.Value
	if s.Device != "" {
		line, err := ioDeviceLine(s)
		if err != nil {
			return fmt.Errorf("%s %s: %w", s.File, s.Device, err)
		}
		value = line
	}
	if err := os.WriteFile(filepath.Join(cgroupPath, s.File), []byte(value), 0o200); err != nil {
		// Without its controller the cgroup has no such file, and making
		// one is refused as EACCES, to root too. Not enabled from here:
		// only slinit knows which service would run in the cgroup above,
		// which could not be entered any more.
		if ctrl, _, ok := strings.Cut(s.File, "."); ok && ctrl != "cgroup" && !slices.Contains(AvailableControllers(cgroupPath), ctrl) {
			return fmt.Errorf("write %s = %s: %w: the %s controller is not enabled for %s; a %s setting in the service's description enables it at the next start",
				s.File, value, err, ctrl, cgroupPath, ctrl)
		}
		return fmt.Errorf("write %s = %s: %w", s.File, value, err)
	}
	if s.File == "io.weight" && s.Device != "" {
		writeBFQWeight(cgroupPath, value)
	}
	return nil
}

// writeBFQWeight writes a per-device io.weight line ("MAJ:MIN W") to
// io.bfq.weight as well, scaled to BFQ's range, as systemd's
// set_bfq_weight does: BFQ reads only its own file. Absent without BFQ,
// which is fine.
func writeBFQWeight(cgroupPath, line string) {
	dev, w, ok := strings.Cut(line, " ")
	if !ok {
		return
	}
	n, err := strconv.ParseUint(w, 10, 64)
	if err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(cgroupPath, "io.bfq.weight"), []byte(dev+" "+strconv.FormatUint(bfqWeight(n), 10)), 0o200)
}

// BFQWeight is bfqWeight, for slinit-logind's session limits.
func BFQWeight(w uint64) uint64 { return bfqWeight(w) }

// bfqWeight is systemd's BFQ_WEIGHT: io.weight's 1..10000 (default 100)
// onto io.bfq.weight's 1..1000 (default 100), each side of the default.
func bfqWeight(w uint64) uint64 {
	if w <= 100 {
		return 100 - (100-w)*(100-1)/(100-1)
	}
	return 100 + (w-100)*(1000-100)/(10000-100)
}
