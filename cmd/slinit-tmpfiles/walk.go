package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// How deep Z, A, H, T, K and C go, and how long the path of what they
// reach may be. Whoever owns the tree chooses both, and each level holds
// a descriptor and its path. 2048 levels are systemd's ITEM_DO_DEPTH_MAX,
// the most a path of PATH_MAX can have; a tree is longer than either only
// when it was made by relative paths. Variables for the tests.
var (
	maxWalkLevels = 2048
	maxWalkPath   = 64 << 10
)

// tooDeep is the error for a directory the walk does not go into.
func tooDeep(path string) error {
	if strings.Count(path, "/") <= maxWalkLevels && len(path) <= maxWalkPath {
		return nil
	}
	// The path itself may be 64 KiB: its beginning tells whose it is.
	if len(path) > 256 {
		path = path[:256] + "..."
	}
	return fmt.Errorf("%s: directories nested too deep, not going further down", path)
}

// listDir reads the names in the directory fd (an O_PATH descriptor will
// do), which is at path. One removed meanwhile has none.
func listDir(fd int, path string) ([]string, error) {
	if err := tooDeep(path); err != nil {
		return nil, err
	}
	return readNames(fd, path, 0)
}

// readNames is listDir without the limits, opening with flags added. The
// descriptor is one of its own, so fd's position stays where it is.
func readNames(fd int, path string, flags int) ([]string, error) {
	dfd, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|flags, 0)
	if err == unix.EPERM && flags != 0 {
		dfd, err = unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	d := os.NewFile(uintptr(dfd), path)
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil // removed meanwhile: readdir(3) calls that the end
	}
	return names, err
}
