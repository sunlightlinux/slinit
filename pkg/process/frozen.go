package process

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// errCgroupFrozen is a start refused because its cgroup is frozen.
var errCgroupFrozen = errors.New("the cgroup is frozen (slinitctl thaw)")

// refuseFrozenCgroup returns an error when path, or a cgroup above it, is
// frozen. A child born in a frozen cgroup (CLONE_INTO_CGROUP) stops before
// its exec, and the fork returns only after that exec: it held the thread
// that forked, the scheduling lock and so all of PID 1, for good, as the
// thaw waits for that lock too.
func refuseFrozenCgroup(path string) error {
	for p := filepath.Clean(path); strings.HasPrefix(p, cgroupRoot+"/"); p = filepath.Dir(p) {
		b, err := os.ReadFile(p + "/cgroup.freeze")
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(b)) == "1" {
			return fmt.Errorf("%s: %w", p, errCgroupFrozen)
		}
	}
	return nil
}
