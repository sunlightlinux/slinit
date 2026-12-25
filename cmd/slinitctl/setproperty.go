package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/process"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// set-property, systemctl's: change a running service's resource
// limits now — MemoryMax=1G, CPUQuota=50%, IOReadBandwidthMax=/dev/sda 10M,
// or slinit's own cgroup-* keys — written into its cgroup. Runtime only,
// as systemctl set-property --runtime: the next start applies the
// description again, which is where a lasting change belongs.

// setPropertySettings turns the properties into the cgroup settings they
// make, refusing one that is not a cgroup setting (it cannot change in a
// running service). Of those for the same limit the last one given
// counts, whatever they are called: MemoryMax=, MemoryLimit= and
// cgroup-memory-max= are one.
func setPropertySettings(props []string, notes io.Writer) ([]config.CgroupSetting, error) {
	type given struct {
		at       int
		text     string
		name     string   // "" for a native setting
		limits   []string // see limitsOf
		settings []config.CgroupSetting
	}
	// drops reports whether nothing of old is left once p is applied.
	drops := func(p, old given) bool {
		for _, l := range old.limits {
			if !slices.Contains(p.limits, l) {
				return false
			}
		}
		if len(old.limits) == 0 {
			return false
		}
		if p.name == "" || old.name == "" || p.settings != nil {
			return true
		}
		// Two of systemd's names. The converter knows what a second
		// AllowedCPUs= does to the first, and it makes one line of
		// CPUQuota= and CPUQuotaPeriodSec=.
		if p.name == "CPUQuotaPeriodSec" || old.name == "CPUQuotaPeriodSec" {
			return false
		}
		return p.name != old.name || old.settings != nil
	}
	var kept []given
	var resets []string
	for at, text := range props {
		p := given{at: at, text: text}
		k, v, ok := strings.Cut(text, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("property %q is not NAME=VALUE", text)
		}
		if native := ioDeviceNames[k]; native != "" && strings.TrimSpace(v) == "" {
			// For every device, under either name.
			left := kept[:0]
			for _, old := range kept {
				had := len(old.limits)
				old.limits, old.settings = withoutDevices(native, old.limits, old.settings)
				if had == 0 || len(old.limits) > 0 {
					left = append(left, old)
				}
			}
			kept, resets = left, append(resets, text)
			continue
		}
		if k[0] >= 'A' && k[0] <= 'Z' {
			// Before a later value drops it: one that is not valid fails
			// the command wherever it stands.
			if err := checkProperty(k, text); err != nil {
				return nil, err
			}
			p.name = k
			if s, ok := plainValue(k, strings.TrimSpace(v)); ok {
				p.settings = []config.CgroupSetting{s}
				p.limits = limitsOf(s)
			} else if native := ioDeviceNames[k]; native != "" {
				if s, err := nativeSettings(native + "=" + v); err == nil {
					p.limits = limitsOf(s...)
				} else {
					return nil, fmt.Errorf("%s: %w", k, err)
				}
			} else if file := propertyFiles[k]; file != "" {
				p.limits = []string{file}
			}
		} else {
			var err error
			if p.settings, err = nativeSettings(text); err != nil {
				return nil, err
			}
			p.limits = limitsOf(p.settings...)
		}
		kept = slices.DeleteFunc(kept, func(old given) bool { return drops(p, old) })
		kept = append(kept, p)
	}

	type ordered struct {
		at int
		config.CgroupSetting
	}
	var all []ordered
	var systemd []string
	for _, p := range kept {
		for _, s := range p.settings {
			all = append(all, ordered{p.at, s})
		}
		if p.settings == nil {
			systemd = append(systemd, p.text)
		}
	}
	if len(systemd) > 0 {
		lines, err := runProperties(systemd, true, notes)
		if err != nil {
			return nil, err
		}
		for _, l := range lines {
			settings, err := nativeSettings(l)
			if err != nil {
				return nil, err
			}
			for _, s := range settings {
				at := 0
				for _, p := range kept {
					if slices.ContainsFunc(limitsOf(s), func(l string) bool { return slices.Contains(p.limits, l) }) {
						at = p.at
					}
				}
				all = append(all, ordered{at, s})
			}
		}
	}
	// A value the converter refused, with a warning, makes no setting.
	for _, p := range kept {
		if len(p.limits) > 0 && !slices.ContainsFunc(all, func(s ordered) bool {
			return slices.ContainsFunc(limitsOf(s.CgroupSetting), func(l string) bool {
				return slices.Contains(p.limits, l) || l == "cpu.idle" && p.limits[0] == "cpu.weight"
			})
		}) {
			return nil, fmt.Errorf("%s sets nothing", p.text)
		}
	}
	for _, r := range resets {
		fmt.Fprintf(notes, "slinitctl: NOTE: %s takes back what was given before it; to change a limit the service has, name the device\n", r)
	}
	if len(all) == 0 {
		if len(props) == 0 {
			return nil, fmt.Errorf("no property given")
		}
		return nil, fmt.Errorf("the properties make no cgroup setting")
	}
	slices.SortStableFunc(all, func(a, b ordered) int { return a.at - b.at })
	settings := make([]config.CgroupSetting, len(all))
	for i, s := range all {
		settings[i] = s.CgroupSetting
	}
	return settings, nil
}

// checkProperty is the error of a value the converter would leave out with
// a warning.
func checkProperty(name, text string) error {
	if propertyFiles[name] == "" && ioDeviceNames[name] == "" {
		return nil
	}
	_, warns, err := config.SystemdProperties([]string{text})
	if err != nil {
		return err
	}
	for _, w := range warns {
		if w.Level == "WARN" && strings.Contains(w.Msg, " ignored") {
			return errors.New(w.Msg)
		}
	}
	return nil
}

// withoutDevices takes the limits out that native, a setting with a
// device, makes for any device.
func withoutDevices(native string, limits []string, settings []config.CgroupSetting) ([]string, []config.CgroupSetting) {
	of := deviceLimits[native]
	n := len(limits)
	limits = slices.DeleteFunc(slices.Clone(limits), func(l string) bool {
		f := strings.Fields(l) // see limitsOf
		return f[0] == of.file && len(f) > 1 && strings.Join(f[2:], " ") == of.key
	})
	if len(limits) == n {
		return limits, settings
	}
	var left []config.CgroupSetting
	for _, s := range settings {
		if s.File == of.file {
			if of.key == "" {
				continue
			}
			f := slices.DeleteFunc(strings.Fields(s.Value), func(kv string) bool { return strings.HasPrefix(kv, of.key+"=") })
			if s.Value = strings.Join(f, " "); !strings.Contains(s.Value, "=") {
				continue
			}
		}
		left = append(left, s)
	}
	return limits, left
}

// nativeSettings is the cgroup settings one line of a description makes.
func nativeSettings(line string) ([]config.CgroupSetting, error) {
	key, _, _ := strings.Cut(line, "=")
	key = strings.TrimSpace(key)
	if !strings.HasPrefix(key, "cgroup-") || strings.ContainsAny(line, "\r\n") {
		return nil, fmt.Errorf("%s is not a resource setting set-property can change in a running service", key)
	}
	desc, err := config.Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+line+"\n"), "set-property", "set-property")
	if err != nil {
		return nil, err
	}
	if len(desc.CgroupSettings) == 0 {
		return nil, fmt.Errorf("%s makes no cgroup setting", line)
	}
	return desc.CgroupSettings, nil
}

// limitsOf names the limits the settings write: a cgroup file, and in the
// io files, which have a line for each device, the device and the key.
func limitsOf(settings ...config.CgroupSetting) (limits []string) {
	for _, s := range settings {
		if !strings.HasPrefix(s.File, "io.") {
			limits = append(limits, s.File)
			continue
		}
		dev, f := s.Device, strings.Fields(s.Value)
		if dev == "" && len(f) > 1 {
			dev, f = f[0], f[1:]
		}
		if dev == "default" { // io.weight's
			dev = ""
		}
		for _, kv := range f {
			key, _, ok := strings.Cut(kv, "=")
			if !ok {
				key = ""
			}
			limits = append(limits, strings.TrimRight(s.File+" "+dev+" "+key, " "))
		}
	}
	return limits
}

// plainValue is the setting of a property whose value takes the limit
// away. That is the description's default, so the converter writes nothing
// for it, but a running service has a limit to lift.
func plainValue(name, value string) (config.CgroupSetting, bool) {
	file := propertyFiles[name]
	switch name {
	case "MemoryMax", "MemoryHigh", "MemorySwapMax", "MemoryZSwapMax", "MemoryLimit":
		return config.CgroupSetting{File: file, Value: "max"}, value == "infinity" || value == ""
	case "TasksMax":
		return config.CgroupSetting{File: file, Value: "max"}, value == "infinity"
	case "CPUQuota":
		// The line is "max" and the period stays as it was.
		return config.CgroupSetting{File: file, Value: "max"}, value == "infinity" || value == ""
	case "MemoryMin", "MemoryLow":
		return config.CgroupSetting{File: file, Value: "0"}, value == "0" || value == ""
	case "CPUWeight", "CPUShares":
		return config.CgroupSetting{File: file, Value: "100"}, value == ""
	case "IOWeight", "BlockIOWeight":
		return config.CgroupSetting{File: file, Value: "default 100"}, value == ""
	case "AllowedCPUs", "AllowedMemoryNodes":
		// An empty set is what the cgroup above has.
		return config.CgroupSetting{File: file, Value: "\n"}, value == ""
	}
	return config.CgroupSetting{}, false
}

// propertyFiles are the cgroup files of systemd's properties, under every
// name a limit has.
var propertyFiles = map[string]string{
	"MemoryMin": "memory.min", "MemoryLow": "memory.low", "MemoryHigh": "memory.high",
	"MemoryMax": "memory.max", "MemoryLimit": "memory.max",
	"MemorySwapMax": "memory.swap.max", "MemoryZSwapMax": "memory.zswap.max",
	"TasksMax":  "pids.max",
	"CPUWeight": "cpu.weight", "CPUShares": "cpu.weight",
	"CPUQuota": "cpu.max", "CPUQuotaPeriodSec": "cpu.max",
	"IOWeight": "io.weight", "BlockIOWeight": "io.weight",
	"AllowedCPUs": "cpuset.cpus", "AllowedMemoryNodes": "cpuset.mems",
}

// ioDeviceNames are the properties with a device, and slinit's names.
var ioDeviceNames = map[string]string{
	"IOReadBandwidthMax": "cgroup-io-read-bandwidth-max", "IOWriteBandwidthMax": "cgroup-io-write-bandwidth-max",
	"IOReadIOPSMax": "cgroup-io-read-iops-max", "IOWriteIOPSMax": "cgroup-io-write-iops-max",
	"IODeviceWeight": "cgroup-io-device-weight", "IODeviceLatencyTargetSec": "cgroup-io-device-latency-target",
}

// deviceLimits are the file, and the key in a device's line of it, that
// slinit's settings with a device write.
var deviceLimits = map[string]struct{ file, key string }{
	"cgroup-io-read-bandwidth-max": {"io.max", "rbps"}, "cgroup-io-write-bandwidth-max": {"io.max", "wbps"},
	"cgroup-io-read-iops-max": {"io.max", "riops"}, "cgroup-io-write-iops-max": {"io.max", "wiops"},
	"cgroup-io-device-weight": {"io.weight", ""}, "cgroup-io-device-latency-target": {"io.latency", "target"},
}

func cmdSetProperty(w io.Writer, conn net.Conn, args []string) error {
	var name string
	var props []string
	for _, a := range args {
		switch {
		case a == "--runtime":
			// Always so here; accepted for systemctl's command line.
		case strings.HasPrefix(a, "-"):
			return usagef("set-property: unknown option %s", a)
		case name == "":
			name = a
		default:
			props = append(props, a)
		}
	}
	if name == "" || len(props) == 0 {
		return usagef("usage: slinitctl set-property [--runtime] SERVICE PROPERTY=VALUE...")
	}
	settings, err := setPropertySettings(props, w)
	if err != nil {
		return usagef("set-property: %v", err)
	}
	if _, ok := conn.(*dinitConn); ok {
		return fmt.Errorf("set-property: a dinit daemon has no cgroup settings to change")
	}
	handle, err := loadServiceHandle(conn, name)
	if err != nil {
		return err
	}
	cg := fetchShowKeys(conn, handle, "ControlGroup")["ControlGroup"]
	if cg == "" {
		// The daemon-wide --cgroup-path holds every service without a
		// cgroup of its own: a limit written there caps them all.
		return fmt.Errorf("set-property: %s has no cgroup of its own (no slice or cgroup), so there is nothing to change for it alone", name)
	}
	path := "/sys/fs/cgroup" + cg
	var first error
	for _, s := range settings {
		err := service.WriteCgroupSetting(path, process.CgroupSetting{File: s.File, Value: s.Value, Device: s.Device})
		if err != nil {
			fmt.Fprintf(w, "slinitctl: set-property %s: %v\n", name, err)
			if first == nil {
				first = err
			}
		}
	}
	return first
}
