package service

import (
	"os"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A cgroup can outlive a run: processes kill-mode = process spares, a
// payload's own cgroups, a smooth recovery. A value an earlier start wrote
// there and the service no longer has (a reload dropped the line, the boot
// with its startup-* values is over) would hold for the runs to come, as
// nothing writes the file again. So a start writes the kernel's default
// over it, as systemd writes every value at each start. Values slinit did
// not write, an administrator's, are left alone. The device and IP filters
// have the same (hadDeviceFilter).

// cgroupKey names what one setting sets: a file, or in a per-device file
// (io.max) one key of one device's line.
type cgroupKey struct{ file, device, key string }

func keyOfSetting(s process.CgroupSetting) cgroupKey {
	k := cgroupKey{file: s.File, device: s.Device}
	if s.Device != "" {
		if key, _, ok := strings.Cut(s.Value, "="); ok {
			k.key = key
		}
	}
	return k
}

// liftValues are the defaults of the files steadyDefaults does not have.
var liftValues = map[string]string{
	"memory.min":             "0",
	"memory.zswap.max":       "max",
	"memory.zswap.writeback": "1",
	"pids.max":               "max",
	"cpu.max":                "max 100000",
	"cpu.idle":               "0",
	"cpuset.cpus.partition":  "member",
}

// lift is the setting that undoes k; false for a file whose default is not
// known (cgroup-setting takes any).
func (k cgroupKey) lift() (process.CgroupSetting, bool) {
	s := process.CgroupSetting{File: k.file, Device: k.device}
	switch {
	case k.device != "" && k.key != "": // io.max, io.latency
		s.Value = k.key + "=max"
	case k.device != "": // io.weight
		s.Value = "default"
	case strings.HasPrefix(k.file, "hugetlb.") && strings.HasSuffix(k.file, ".max"):
		s.Value = "max"
	default:
		v, ok := liftValues[k.file]
		if !ok {
			v, ok = steadyDefaults[k.file]
		}
		if !ok {
			return s, false
		}
		s.Value = v
	}
	return s, true
}

// cgroupLiftFailed is for a start that failed to launch its process, and may
// not have come to write the cgroup: what it was to lift is left to the next
// one. Caller holds queueMu.
func (sr *ServiceRecord) cgroupLiftFailed() {
	sr.cgroupWritten = append(sr.cgroupWritten, sr.cgroupLifted...)
	sr.cgroupLifted = nil
}

// withLiftedCgroups puts before settings, what a start is about to write,
// the defaults of what earlier starts wrote into the same cgroup and
// settings does not have, and notes settings for the next one. First, as
// cpu.weight is refused while cpu.idle is set. Caller holds queueMu.
func (sr *ServiceRecord) withLiftedCgroups(settings []process.CgroupSetting) []process.CgroupSetting {
	sr.cgroupLifted = nil
	cg := sr.OwnCgroupPath()
	if cg == "" {
		return settings
	}
	now := make([]cgroupKey, 0, len(settings))
	for _, s := range settings {
		now = append(now, keyOfSetting(s))
	}
	before := sr.cgroupWritten
	sr.cgroupWritten = now
	if cg != sr.cgroupWrittenIn {
		sr.cgroupWrittenIn = cg
		return settings
	}
	var out []process.CgroupSetting
	for _, k := range before {
		if slices.Contains(now, k) {
			continue
		}
		if s, ok := k.lift(); ok {
			out = append(out, s)
			sr.cgroupLifted = append(sr.cgroupLifted, k)
		}
	}
	if len(out) == 0 {
		return settings
	}
	if _, err := os.Stat(cg); err != nil {
		return settings // removed since: a new one has the defaults
	}
	return append(out, settings...)
}
