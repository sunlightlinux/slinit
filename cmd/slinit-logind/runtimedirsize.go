package main

import (
	"fmt"
	"math"
	"math/bits"
	"os"
	"strconv"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/config"
)

// The size of a user's runtime directory: logind.conf's
// RuntimeDirectorySize= and RuntimeDirectoryInodesMax=, read as systemd
// reads them (logind-user.c config_parse_tmpfs_size, logind-core.c):
//
//   - RuntimeDirectorySize= is a percentage of physical memory ("10%",
//     "12.5%", "5‰") or a base-1024 size ("512M", "1.5G"), page-aligned;
//     zero is refused. Default 10% of RAM.
//   - RuntimeDirectoryInodesMax= is a base-1024 count ("64K"); 0 is
//     taken, and is tmpfs's "no limit". Default one inode per 4 KiB of
//     the default size — of the 10%, not of a configured size, as in
//     systemd, where the two defaults are set together before the file
//     is read.
//
// Both were fixed at those defaults here, so a machine whose users need
// more (a large Wayland session's shared memory) or less (a shared host)
// could not say so.

// memFallback stands in for MemTotal when /proc/meminfo cannot be read
// (a container without procfs): 10% of it is the 128 MiB this daemon
// has always fallen back to.
const memFallback = 1280 << 20

// memTotal is MemTotal in bytes. /proc/meminfo, not sysinfo(2) as
// limits.go's physicalMemory: the same number, but the namespace tests
// can bind-mount a small one over the file.
func memTotal() uint64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return memFallback
	}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			break
		}
		kb, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil || kb == 0 || kb > math.MaxUint64/1024 {
			break
		}
		return kb * 1024
	}
	return memFallback
}

// physicalMemoryScale is systemd's physical_memory_scale(v, 10000):
// physical memory times v/10000, rounded down to whole pages — but at
// least one page, since a tmpfs of size 0 has no limit at all.
func physicalMemoryScale(permyriad uint64) uint64 {
	ps := uint64(os.Getpagesize())
	pages := memTotal() / ps
	hi, lo := bits.Mul64(pages, permyriad)
	if hi != 0 {
		return math.MaxUint64 / ps * ps
	}
	return max(lo/10000, 1) * ps
}

// runtimeDirectorySize is the default size: 10% of physical memory.
func runtimeDirectorySize() uint64 {
	return physicalMemoryScale(1000)
}

// runtimeDirLimits are the size and inode count makeRuntimeDir mounts
// the tmpfs with, and the properties report.
func (m *manager) runtimeDirLimits() (size, inodes uint64) {
	cfg := m.buttonCfg()
	def := runtimeDirectorySize()
	size = cfg.RuntimeDirectorySize
	if size == 0 {
		size = def
	}
	inodes = (def + 4095) / 4096
	if cfg.runtimeDirInodesSet {
		inodes = cfg.RuntimeDirectoryInodesMax
	}
	return size, inodes
}

// tmpfsSize reads RuntimeDirectorySize=: a percentage first, then a
// size. Anything else, zero, or a size that would not page-align
// without overflowing keeps the fallback and says so.
func (c *buttonConfig) tmpfsSize(value, key, where string, fallback uint64) uint64 {
	warn := func(why string) uint64 {
		c.Warnings = append(c.Warnings, fmt.Sprintf(
			"%s: %s=%q %s; keeping %s", where, key, value, why, describeSize(fallback)))
		return fallback
	}
	if r, isPct, err := config.SystemdPermyriad(value); isPct && err == nil && r > 0 {
		return physicalMemoryScale(uint64(r))
	}
	// As systemd: a malformed or out-of-range percentage falls through
	// to parse_size, which refuses it.
	k, err := config.SystemdSize(value)
	if err != nil {
		return warn("is neither a size nor a percentage of memory")
	}
	if k == 0 {
		return warn("is zero")
	}
	ps := uint64(os.Getpagesize())
	if k > math.MaxUint64-(ps-1) {
		return warn("is out of range")
	}
	return (k + ps - 1) / ps * ps
}

// iecCount reads a base-1024 count, systemd's config_parse_iec_uint64.
func (c *buttonConfig) iecCount(value, key, where string) (uint64, bool) {
	n, err := config.SystemdSize(value)
	if err != nil {
		c.Warnings = append(c.Warnings, fmt.Sprintf(
			"%s: %s=%q is not a count; keeping the previous value", where, key, value))
		return 0, false
	}
	return n, true
}

// describeSize is a size for a warning: "default" for the unset 0.
func describeSize(n uint64) string {
	if n == 0 {
		return "the default"
	}
	return strconv.FormatUint(n, 10)
}
