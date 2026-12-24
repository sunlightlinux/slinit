package journald

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// fullPruner prunes the journal for a sink whose write found the disk full,
// as systemd-journald does. The limits were applied after a rotation only,
// so a journal that could not grow, or get a new file, stopped for good
// next to the rotated files it was to prune.
type fullPruner struct {
	hook func(currentPath string) bool // may be nil
	next time.Time                     // when to try again at the earliest
}

// prune does so when err says that the disk is full, at most once per
// reopenInterval, and reports whether it removed anything.
func (p *fullPruner) prune(err error, currentPath string) bool {
	full := errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
	if !full || p.hook == nil || time.Now().Before(p.next) {
		return false
	}
	p.next = time.Now().Add(reopenInterval)
	return p.hook(currentPath)
}

// Bounds of systemd's min_use (MIN_USE_LOW, MIN_USE_HIGH), which is 2% of
// the file system between them.
const (
	minUseLow  int64 = 1 << 20
	minUseHigh int64 = 16 << 20
)

// MinUse is the VacuumOptions.MinUse of a daemon that starts with the
// journal in dir as it is: what the rotated files take now, and at least 2%
// of the file system (1 to 16 MiB), as systemd-journald has it (min_use,
// patch_min_use). currentPath is not a rotated file.
func MinUse(dir string, suffixes []string, currentPath string) int64 {
	least := minUseLow
	if size, _, err := statfsSize(dir); err == nil {
		least = min(max(size/50, minUseLow), minUseHigh)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return least
	}
	used := int64(0)
	for _, e := range ents {
		path := filepath.Join(dir, e.Name())
		if path == currentPath || !slices.ContainsFunc(suffixes, func(s string) bool { return strings.HasSuffix(path, s) }) {
			continue
		}
		if fi, err := e.Info(); err == nil {
			used += fi.Size()
		}
	}
	return max(least, used)
}
