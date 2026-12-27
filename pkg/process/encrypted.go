package process

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// PathIsEncrypted reports whether the file system path is on is encrypted by
// dm-crypt, as systemd's ConditionPathIsEncrypted= decides it: its block
// device is a dm-crypt one, or every device that one is built on is (LVM on
// LUKS). A path with no block device (tmpfs, a network file system, btrfs over
// several disks) is not, and neither is a symbolic link, which systemd does not
// follow. The error says why there is no answer.
func PathIsEncrypted(path string) (bool, error) {
	var st unix.Stat_t
	// A directory is opened, not only looked at, so that what is to be
	// mounted there on access is. Another file is not: opening a FIFO or a
	// device does something.
	if fd, err := unix.Open(path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0); err == nil {
		err = unix.Fstat(fd, &st)
		unix.Close(fd)
		if err != nil {
			return false, &os.PathError{Op: "stat", Path: path, Err: err}
		}
	} else if err := unix.Lstat(path, &st); err != nil {
		return false, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT == unix.S_IFLNK {
		return false, fmt.Errorf("%s is a symbolic link", path)
	}
	dev := [2]uint32{unix.Major(st.Dev), unix.Minor(st.Dev)}
	if dev[0] == 0 {
		var err error
		if dev, err = btrfsBlockDevice(path); err != nil {
			return false, err
		}
	}
	return deviceEncrypted(filepath.Join(sysDevBlock, fmt.Sprintf("%d:%d", dev[0], dev[1])), 10)
}

// deviceEncrypted answers for the block device whose sysfs directory is dir.
// libcryptsetup starts the name of what it sets up with CRYPT-; dm-verity and
// dm-integrity encrypt nothing, nor does a helper device below a LUKS2 one
// (SUBDEV) used by itself.
func deviceEncrypted(dir string, depth int) (bool, error) {
	if depth == 0 {
		return false, fmt.Errorf("%s: too many devices one on the other", dir)
	}
	uuid, err := os.ReadFile(filepath.Join(dir, "dm", "uuid"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if kind, ok := strings.CutPrefix(string(uuid), "CRYPT-"); ok && !strings.HasPrefix(kind, "VERITY-") &&
		!strings.HasPrefix(kind, "INTEGRITY-") && !strings.HasPrefix(kind, "SUBDEV-") {
		return true, nil
	}
	slaves, err := os.ReadDir(filepath.Join(dir, "slaves"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	for _, s := range slaves {
		if ok, err := deviceEncrypted(filepath.Join(dir, "slaves", s.Name()), depth-1); err != nil || !ok {
			return false, err
		}
	}
	return len(slaves) > 0, nil
}
