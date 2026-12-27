package process

import (
	"os"
	"path/filepath"
	"strings"
)

// procSelfCgroup is a variable for the tests.
var procSelfCgroup = "/proc/self/cgroup"

// CgroupHoldsSelf reports whether the process is in the cgroup at path, or
// in one below it: what signals all of that cgroup signals the caller too.
// It is asked for each time, for slinit moves itself into init.scope once
// the hierarchy is there. The directories are compared, not their names: a
// symlink, /proc/1/root or another mount of the hierarchy leads there too.
// Where /proc cannot be read it says no; see CgroupMayHoldSelf.
func CgroupHoldsSelf(path string) bool {
	held, err := cgroupHoldsSelf(path)
	return held && err == nil
}

// CgroupMayHoldSelf is CgroupHoldsSelf for one about to stop all of the
// cgroup at once: where /proc cannot be read it says yes.
func CgroupMayHoldSelf(path string) bool {
	held, err := cgroupHoldsSelf(path)
	return held || err != nil
}

func cgroupHoldsSelf(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	path = filepath.Clean(path)
	info, statErr := os.Stat(path)
	root := filepath.Clean(cgroupRoot)
	own, err := readOwnCgroup()
	if err != nil {
		return false, err
	}
	// Beside the v1 controllers cgroup v2 is mounted one level down.
	if _, err := os.Stat(root + "/cgroup.procs"); err != nil {
		if hybrid := root + "/unified"; exists(hybrid + "/cgroup.procs") {
			own = hybrid + strings.TrimPrefix(own, root)
			root = hybrid
		}
	}
	for d := own; ; d = filepath.Dir(d) {
		if d == path {
			return true, nil
		}
		if statErr == nil {
			if at, err := os.Stat(d); err == nil && os.SameFile(at, info) {
				return true, nil
			}
		}
		if d == root || d == filepath.Dir(d) {
			return false, nil
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
