package config

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// The limits of a service's slices.
//
// Slice=db.slice was mapped onto slice alone, and nobody read db.slice: a
// MemoryMax= in it, or in system.slice.d/limits.conf, limited nothing and
// nothing said so. slinit has no slice units. The values go on the service as
// slice-setting lines, for its slice and the ones above it, and a start
// writes them into the slices' cgroups.

// sdSliceKeys are the [Slice] keys that become slice-setting: the resource
// control settings the converter writes as cgroup files.
var sdSliceKeys = map[string]bool{
	"MemoryMin": true, "MemoryLow": true, "MemoryHigh": true, "MemoryMax": true, "MemoryLimit": true,
	"MemorySwapMax": true, "MemoryZSwapMax": true, "MemoryZSwapWriteback": true, "TasksMax": true,
	"CPUWeight": true, "CPUShares": true, "CPUQuota": true, "CPUQuotaPeriodSec": true,
	"AllowedCPUs": true, "AllowedMemoryNodes": true,
	"IOWeight": true, "IODeviceWeight": true, "IODeviceLatencyTargetSec": true,
	"IOReadBandwidthMax": true, "IOWriteBandwidthMax": true, "IOReadIOPSMax": true, "IOWriteIOPSMax": true,
}

// sdSliceSilent are the ones that ask for nothing slinit would do: it has
// the kernel account wherever a controller is on.
func sdSliceSilent(key string) bool { return strings.HasSuffix(key, "Accounting") }

// applySystemdSlices reads the slice units of the service's slice.
func applySystemdSlices(cfg *SystemdConfig, unitDirs []string) []SystemdWarning {
	slice, ok := cfg.hasMapped("slice")
	if !ok {
		slice = cfg.delegateSlice
	}
	if slice == "" {
		return nil
	}
	dirs := append(slices.Clone(unitDirs), filepath.Dir(cfg.unitPath))
	var warns []SystemdWarning
	levels := strings.Split(slice, "/")
	for i, unit := range levels {
		w := cfg.applySystemdSlice(strings.Join(levels[:i+1], "/"), unit, dirs, unitDirs)
		warns = append(warns, w...)
	}
	return warns
}

// applySystemdSlice maps the unit, foo.slice, whose cgroup is slice. One
// without a unit file has its drop-ins all the same (system.slice.d).
func (cfg *SystemdConfig) applySystemdSlice(slice, unit string, dirs, unitDirs []string) (warns []SystemdWarning) {
	say := func(level, format string, args ...any) {
		warns = append(warns, SystemdWarning{level, unit + ": " + fmt.Sprintf(format, args...)})
	}
	cfg.sources.search(unit, dirs)
	file := firstUnitEntry(unit, dirs)
	var texts []string
	var err error
	if file != "" {
		if systemdUnitMasked(file) {
			return nil
		}
		texts, _, warns, err = readUnitAndDropins(cfg.sources, cfg.scope, file, unitDirs, unit)
	} else {
		var dropins []string
		dropins, warns, err = systemdDropins(cfg.scope, unitDirs, unit)
		if err == nil {
			cfg.sources.dropins(cfg.scope, unitDirs, unit, dropins)
			for _, p := range dropins {
				b, rerr := readUnitFile(p)
				if rerr != nil {
					say("WARN", "drop-in %s: %v — not read", p, rerr)
					continue
				}
				texts = append(texts, string(b))
			}
		}
	}
	if err != nil {
		if unitReadFails(err) {
			cfg.errs = append(cfg.errs, fmt.Sprintf("%s: %v", unit, err))
		}
		say("WARN", "%v — its limits are not applied", err)
		return warns
	}
	// The keys go through the converter's own reading of them, as those of
	// a service.
	var body strings.Builder
	var left []string
	for _, text := range texts {
		sec := ""
		for _, raw := range joinSystemdLines(text) {
			line := strings.TrimSpace(raw)
			if m := sectionRe().FindStringSubmatch(line); m != nil {
				sec = m[1]
				continue
			}
			m := kvRe().FindStringSubmatch(line)
			if m == nil || sec != "Slice" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
				continue
			}
			switch key := m[1]; {
			case sdSliceKeys[key]:
				body.WriteString(endLine(line) + "\n")
			case !sdSliceSilent(key) && !slices.Contains(left, key):
				left = append(left, key)
			}
		}
	}
	if len(left) > 0 {
		say("WARN", "[Slice] %s= not carried: slinit sets a slice's cgroup values, not its filters or policies", strings.Join(left, "=, "))
	}
	if body.Len() == 0 {
		return warns
	}
	name := strings.TrimSuffix(unit, ".slice")
	sub := &SystemdConfig{scope: cfg.scope, svcName: name, unitPath: filepath.Join(path.Dir(cfg.unitPath), unit), svcType: "process", restart: "no"}
	w := parseSystemdUnit(sub, "[Service]\nExecStart=/bin/true\n"+body.String())
	for _, w := range dropImpliedSlice(sub, w) {
		if !strings.Contains(w.Msg, "cgroup of the service's own only") {
			say(w.Level, "%s", strings.TrimPrefix(w.Msg, "[Service] "))
		}
	}
	if len(sub.errs) > 0 {
		say("WARN", "%s — its limits are not applied", strings.Join(sub.errs, "; "))
		return warns
	}
	lines := "type = internal\n"
	for _, kv := range sub.mapped {
		if strings.HasPrefix(kv.key, "cgroup-") {
			op := " = "
			if k, ok := strings.CutSuffix(kv.key, "+"); ok {
				kv.key, op = k, " += "
			}
			lines += kv.key + op + kv.value + "\n"
		}
	}
	desc, err := Parse(strings.NewReader(lines), name, unit)
	if err != nil {
		say("WARN", "%v — its limits are not applied", err)
		return warns
	}
	var set []string
	for _, s := range desc.CgroupSettings {
		v := slice + " " + s.File + " "
		if s.Device != "" {
			v += s.Device + " "
		}
		cfg.mapped = append(cfg.mapped, kvPair{"slice-setting+", v + s.Value})
		set = append(set, s.File)
	}
	if len(set) > 0 {
		say("NOTE", "read for its limits (%s): they are written when a service in the slice starts", strings.Join(set, " "))
	}
	return warns
}
