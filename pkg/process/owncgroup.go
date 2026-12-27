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
func CgroupHoldsSelf(path string) bool {
	if path == "" {
		return false
	}
	path = filepath.Clean(path)
	info, statErr := os.Stat(path)
	root, own := filepath.Clean(cgroupRoot), ownCgroup()
	// Beside the v1 controllers cgroup v2 is mounted one level down.
	if _, err := os.Stat(root + "/cgroup.procs"); err != nil {
		if hybrid := root + "/unified"; exists(hybrid + "/cgroup.procs") {
			own = hybrid + strings.TrimPrefix(own, root)
			root = hybrid
		}
	}
	for d := own; ; d = filepath.Dir(d) {
		if d == path {
			return true
		}
		if statErr == nil {
			if at, err := os.Stat(d); err == nil && os.SameFile(at, info) {
				return true
			}
		}
		if d == root || d == filepath.Dir(d) {
			return false
		}
	}
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
