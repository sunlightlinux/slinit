package service

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// PressureExport is memory-pressure-export (and the cpu and io ones),
// systemd's MemoryPressureWatch=: whether the service is told, through
// $MEMORY_PRESSURE_WATCH and $MEMORY_PRESSURE_WRITE, to watch the
// pressure of its own cgroup. Not to be confused with
// memory-pressure-watch, where slinit watches it and emits an event.
type PressureExport uint8

const (
	// PressureExportAuto exports when the service's cgroup accounts the
	// resource: memory always, cpu and io when the service sets a value
	// of theirs (systemd's auto, with its default memory accounting).
	PressureExportAuto PressureExport = iota
	PressureExportYes
	// PressureExportNo tells the service not to watch:
	// $*_PRESSURE_WATCH is /dev/null.
	PressureExportNo
	// PressureExportSkip sets neither variable.
	PressureExportSkip
)

func (p PressureExport) String() string {
	switch p {
	case PressureExportYes:
		return "yes"
	case PressureExportNo:
		return "no"
	case PressureExportSkip:
		return "skip"
	}
	return "auto"
}

// ParsePressureExport takes auto, skip or a boolean, as systemd's
// config_parse_pressure_watch.
func ParsePressureExport(s string) (PressureExport, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "auto":
		return PressureExportAuto, nil
	case "skip":
		return PressureExportSkip, nil
	case "yes", "true", "on", "1", "y", "t":
		return PressureExportYes, nil
	case "no", "false", "off", "0", "n", "f":
		return PressureExportNo, nil
	}
	return 0, fmt.Errorf("invalid value %q (expected auto, yes, no or skip)", s)
}

// SetPressureExport records memory-, cpu- and io-pressure-export.
func (sr *ServiceRecord) SetPressureExport(memory, cpu, io PressureExport) {
	sr.pressureExport = [3]PressureExport{memory, cpu, io}
}

// PressureExports reports memory-, cpu- and io-pressure-export.
func (sr *ServiceRecord) PressureExports() [3]PressureExport { return sr.pressureExport }

// pressureWatches are the PSI watches a start hands the service. A
// watch needs a cgroup that is the service's alone (exclusiveCgroup):
// another one's pressure is not the service's, and its file is not the
// service's user's to own.
func (sr *ServiceRecord) pressureWatches() []process.PressureWatch {
	own := sr.exclusiveCgroup()
	res := [3]struct {
		name      string
		threshold time.Duration
		auto      bool
	}{
		{"memory", sr.psiMemThr, true},
		{"cpu", sr.psiCPUThr, sr.setsCgroupFile(func(f string) bool { return f == "cpu.weight" || f == "cpu.max" })},
		{"io", sr.psiIOThr, sr.setsCgroupFile(func(f string) bool { return strings.HasPrefix(f, "io.") })},
	}
	var out []process.PressureWatch
	for i, r := range res {
		w := process.PressureWatch{Resource: r.name, Threshold: r.threshold}
		switch sr.pressureExport[i] {
		case PressureExportSkip:
			continue
		case PressureExportNo:
			w.Off = true
		case PressureExportYes:
			if !own {
				continue
			}
		case PressureExportAuto:
			if !own || !r.auto {
				continue
			}
		}
		out = append(out, w)
	}
	return out
}

// setsCgroupFile reports a cgroup-* or startup-* value of the service's
// for a file match accepts.
func (sr *ServiceRecord) setsCgroupFile(match func(string) bool) bool {
	for _, set := range [][]process.CgroupSetting{sr.cgroupSettings, sr.startupCgroupSettings} {
		for _, s := range set {
			if match(s.File) {
				return true
			}
		}
	}
	return false
}

// exclusiveCgroup reports whether the service's cgroup is its alone,
// so its PSI files may be handed to the service's user. systemd's
// always is; slinit's cgroup = may name the root, a slice, the
// daemon's shared default cgroup or one that holds another service's,
// and those stay root's, as the device and IP filters refuse them
// (loader.go's cgroupFilterProblem and cgroupFilterShared). A service
// loaded later into the cgroup is not seen; the manual page says the
// cgroup must be the service's alone.
func (sr *ServiceRecord) exclusiveCgroup() bool {
	p := sr.OwnCgroupPath()
	if p == "" {
		return false
	}
	p = filepath.Clean(p)
	if p == "/sys/fs/cgroup" || strings.HasSuffix(filepath.Base(p), ".slice") {
		return false
	}
	holds := func(other string) bool {
		other = filepath.Clean(other)
		return other != "." && (other == p || strings.HasPrefix(other, p+"/"))
	}
	if d := sr.services.DefaultCgroupPath(); d != "" && holds(d) {
		return false
	}
	for _, s := range sr.services.ListServices() {
		if r := s.Record(); r != sr && r.EffectiveCgroupPath() != "" && holds(r.EffectiveCgroupPath()) {
			return false
		}
	}
	return true
}

// pressureUnset are the pressure variables unset-environment names.
func (sr *ServiceRecord) pressureUnset() []string {
	var out []string
	for _, name := range sr.UnsetEnvironment() {
		if strings.HasSuffix(name, "_PRESSURE_WATCH") || strings.HasSuffix(name, "_PRESSURE_WRITE") {
			out = append(out, name)
		}
	}
	return out
}
