package process

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
)

// What slinit-runner needs of the cgroup it runs in. It is a Go program of
// up to seven threads, and the pages of its file count too: with 16 MiB it
// was killed now and then, with 20 never. Runners under way may be in the
// same cgroup and not have all of theirs yet.
const (
	runnerTasks      = 16
	runnerTasksMore  = 8
	runnerMemory     = 32 << 20
	runnerMemoryMore = 8 << 20
)

// runnersStarting counts the runners between their fork and their exec.
var runnersStarting atomic.Int64

// runnerHasRoom reports whether the runner fits in the cgroup p's process
// starts in, under the limits of that cgroup and of those above it. Without
// room for it a command that could run would not.
func runnerHasRoom(p ExecParams) bool {
	dir, settings := filepath.Clean(p.CgroupPath), p.CgroupSettings
	if p.CgroupPath == "" || validateCgroupPath(dir) != nil {
		dir, settings = ownCgroup(), nil
	}
	more := uint64(max(0, runnersStarting.Load()))
	root := filepath.Clean(cgroupRoot)
	for ; ; dir, settings = filepath.Dir(dir), nil {
		if !roomIn(dir, "pids.max", settings, runnerTasks+more*runnerTasksMore) ||
			!roomIn(dir, "memory.max", settings, runnerMemory+more*runnerMemoryMore) ||
			!roomIn(dir, "memory.high", settings, runnerMemory+more*runnerMemoryMore) {
			return false
		}
		if dir == root || len(dir) <= len(root) {
			return true
		}
	}
}

// roomIn reports whether need is left under the limit in file. settings,
// which are written before the fork, replace what the file says now.
func roomIn(dir, file string, settings []CgroupSetting, need uint64) bool {
	b, _ := os.ReadFile(filepath.Join(dir, file))
	limit, limited := cgroupNumber(string(b))
	for _, s := range settings {
		if s.File == file {
			if n, ok := cgroupNumber(s.Value); ok || strings.TrimSpace(s.Value) == "max" {
				limit, limited = n, ok
			}
		}
	}
	if !limited {
		return true
	}
	if limit < need {
		return false
	}
	kind, _, _ := strings.Cut(file, ".")
	b, _ = os.ReadFile(filepath.Join(dir, kind+".current"))
	used, _ := cgroupNumber(string(b))
	if used <= limit-need {
		return true
	}
	if kind != "memory" {
		return false
	}
	// The kernel takes cached file pages back first.
	b, _ = os.ReadFile(filepath.Join(dir, "memory.stat"))
	for _, line := range strings.Split(string(b), "\n") {
		name, v, _ := strings.Cut(line, " ")
		if name == "inactive_file" || name == "active_file" {
			n, _ := strconv.ParseUint(v, 10, 64)
			used -= min(used, n)
		}
	}
	return used <= limit-need
}

// cgroupNumber reads a limit as the kernel does, with its suffixes; false
// is no limit ("max", or nothing to read).
func cgroupNumber(s string) (uint64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || s == "max" {
		return 0, false
	}
	shift := 0
	if i := strings.IndexByte("KMGTPE", s[len(s)-1]&^0x20); i >= 0 && !strings.HasPrefix(s, "0x") {
		s, shift = s[:len(s)-1], 10*(i+1)
	}
	n, err := strconv.ParseUint(s, 0, 64)
	if err != nil || n<<shift>>shift != n {
		return 0, false
	}
	return n << shift, true
}

// ownCgroup is the cgroup slinit is in, the one a child of it starts in.
func ownCgroup() string {
	own, _ := readOwnCgroup()
	return own
}

// readOwnCgroup is ownCgroup, the root of the hierarchy with an error where
// it cannot be read. With no descriptor free it takes one of the reserve.
func readOwnCgroup() (string, error) {
	var b []byte
	err := WithDescriptorReserve(func() (err error) {
		b, err = os.ReadFile(procSelfCgroup)
		return err
	})
	for _, line := range strings.Split(string(b), "\n") {
		if own, ok := strings.CutPrefix(line, "0::"); ok && !strings.Contains(own, "..") {
			return filepath.Join(cgroupRoot, own), nil
		}
	}
	return filepath.Clean(cgroupRoot), err
}
