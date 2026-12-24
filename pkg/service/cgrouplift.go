package service

import (
	"os"
	"path/filepath"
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

// withLiftedCgroups puts before settings, what a start is about to write,
// the defaults of what earlier starts wrote into the same cgroup and
// settings does not have. First, as cpu.weight is refused while cpu.idle is
// set. What a start writes is noted only when it comes to that
// (ApplyStartCgroups): one that fails before leaves the lifts to the next,
// and no value of its own there to lift. Caller holds queueMu.
func (sr *ServiceRecord) withLiftedCgroups(settings []process.CgroupSetting) []process.CgroupSetting {
	cg := sr.OwnCgroupPath()
	if cg == "" || cg != sr.cgroupWrittenIn {
		return settings
	}
	var out []process.CgroupSetting
	for _, w := range sr.cgroupWritten {
		k := keyOfSetting(w)
		if hasCgroupKey(settings, k) {
			continue
		}
		if s, since, ok := sr.othersCgroupSetting(cg, k); since {
			continue
		} else if ok {
			out = append(out, s)
		} else if s, ok := k.lift(); ok {
			out = append(out, s)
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

func hasCgroupKey(settings []process.CgroupSetting, k cgroupKey) bool {
	return slices.ContainsFunc(settings, func(s process.CgroupSetting) bool { return keyOfSetting(s) == k })
}

// othersCgroupSetting is for a value k of sr's in a cgroup that another
// service that is up has written k into as well: the limit is that service's
// then, and stays. since says that it wrote there after sr did, so that the
// file has its value already, or what slinitctl set-property made of it;
// else s is the value to put back. Caller holds queueMu.
func (sr *ServiceRecord) othersCgroupSetting(cg string, k cgroupKey) (s process.CgroupSetting, since, ok bool) {
	var last uint64
	for _, svc := range sr.services.ListServices() {
		r := svc.Record()
		if r == sr || r.cgroupWrittenIn != cg || r.state.Load() == StateStopped || r.cgroupWrittenNo < last {
			continue
		}
		for _, w := range slices.Backward(r.cgroupWritten) { // the last one holds
			if keyOfSetting(w) == k {
				s, last, ok = w, r.cgroupWrittenNo, true
				break
			}
		}
	}
	return s, last > sr.cgroupWrittenNo, ok
}

// setCgroupWritten notes what the last start wrote, where, and as which of
// the set's writes. Caller holds queueMu.
func (sr *ServiceRecord) setCgroupWritten(settings []process.CgroupSetting, cg string, no uint64) {
	sr.cgroupWritten, sr.cgroupWrittenIn, sr.cgroupWrittenNo = settings, cg, no
	if cg == "" {
		return
	}
	ss, key := sr.services, filepath.Clean(cg)
	if ss.cgroupWriters == nil {
		ss.cgroupWriters = make(map[string][]*ServiceRecord)
	}
	if !slices.Contains(ss.cgroupWriters[key], sr) {
		ss.cgroupWriters[key] = append(ss.cgroupWriters[key], sr)
	}
}

// cgroupRemoved is told when slinit has removed a cgroup: nobody's values
// are in it any more. One made again at the same path, by the next start of
// a service that shares it, has only that service's. Caller holds queueMu.
func (ss *ServiceSet) cgroupRemoved(path string) {
	path = filepath.Clean(path)
	for _, r := range ss.cgroupWriters[path] {
		if filepath.Clean(r.cgroupWrittenIn) == path {
			r.cgroupWritten, r.cgroupWrittenIn = nil, ""
		}
	}
	delete(ss.cgroupWriters, path)
}

// noteRetuned keeps cgroupWritten at what the service wants in file now,
// once the boot is over or a shutdown begins. Caller holds queueMu.
func (sr *ServiceRecord) noteRetuned(file, value string) {
	for i, w := range sr.cgroupWritten {
		if w.File == file && w.Device == "" {
			sr.cgroupWritten[i].Value = value
		}
	}
}
