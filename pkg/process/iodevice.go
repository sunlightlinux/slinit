package process

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"strings"

	"golang.org/x/sys/unix"
)

// The per-device io settings (systemd's IOReadBandwidthMax=,
// IODeviceWeight=, IODeviceLatencyTargetSec= ...) name a device by path,
// and the cgroup files want its MAJ:MIN. As systemd does, the path is
// resolved when the setting is written — when the service starts — not
// when the description is loaded: a number fixed at load names whatever
// disk holds it after the next reboot.

var majMinRE = regexp.MustCompile(`^[0-9]+:[0-9]+$`)

// sysDevBlock is /sys/dev/block, a variable for the tests.
var sysDevBlock = "/sys/dev/block"

// resolveIODevice is systemd's lookup_block_device: a MAJ:MIN is taken
// as it is; a block device node names itself, any other path the block
// device its file system is on; and a partition is replaced by its whole
// disk, where the io controller keeps its per-device state.
func resolveIODevice(path string) (string, error) {
	if majMinRE.MatchString(path) {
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
	if unix.Major(dev) == 0 {
		// tmpfs, overlayfs, btrfs subvolumes: an anonymous device the io
		// controller knows nothing about.
		return "", fmt.Errorf("%s is not on a block device", path)
	}
	return wholeDisk(unix.Major(dev), unix.Minor(dev)), nil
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
	if d := strings.TrimSpace(string(b)); majMinRE.MatchString(d) {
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
		return fmt.Errorf("write %s = %s: %w", s.File, value, err)
	}
	return nil
}
