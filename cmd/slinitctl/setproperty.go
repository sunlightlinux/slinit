package main

import (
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
// running service).
func setPropertySettings(props []string, notes io.Writer) ([]config.CgroupSetting, error) {
	// Lifting a limit: infinity is the description's default, so the
	// loader writes nothing for it, but a running service has a limit
	// to lift. Written as the cgroup's "max" directly.
	var lifted []config.CgroupSetting
	var rest []string
	// The lifted ones are written first: a value given before one for the
	// same property would come after it, so it is dropped.
	lift := func(k string, s config.CgroupSetting) {
		rest = slices.DeleteFunc(rest, func(p string) bool { return strings.HasPrefix(p, k+"=") })
		lifted = append(lifted, s)
	}
	for _, p := range props {
		k, v, given := strings.Cut(p, "=") // a name without "=" is refused below
		if s, ok := resettable[k]; ok && given && v == "" {
			lift(k, s)
			continue
		}
		if f, ok := liftable[k]; ok && (v == "infinity" || (k == "CPUQuota" && given && v == "")) {
			lift(k, config.CgroupSetting{File: f, Value: "max"})
			continue
		}
		rest = append(rest, p)
	}
	if len(rest) == 0 {
		if len(lifted) == 0 {
			return nil, fmt.Errorf("no property given")
		}
		return lifted, nil
	}
	lines, err := runProperties(rest, true, notes)
	if err != nil {
		return nil, err
	}
	var body strings.Builder
	body.WriteString("type = process\ncommand = /bin/true\n")
	for _, l := range lines {
		key, _, _ := strings.Cut(l, "=")
		key = strings.TrimSpace(key)
		if !strings.HasPrefix(key, "cgroup-") {
			return nil, fmt.Errorf("%s is not a resource setting set-property can change in a running service", key)
		}
		body.WriteString(l + "\n")
	}
	desc, err := config.Parse(strings.NewReader(body.String()), "set-property", "set-property")
	if err != nil {
		return nil, err
	}
	if len(desc.CgroupSettings) == 0 && len(lifted) == 0 {
		return nil, fmt.Errorf("the properties make no cgroup setting")
	}
	return append(lifted, desc.CgroupSettings...), nil
}

// liftable are the limits infinity lifts, and their cgroup files
// (CPUQuota= with nothing lifts cpu.max). The cpu.max line is "max" and
// the period stays as it was.
var liftable = map[string]string{
	"MemoryMax": "memory.max", "MemoryHigh": "memory.high", "MemorySwapMax": "memory.swap.max",
	"MemoryZSwapMax": "memory.zswap.max", "TasksMax": "pids.max", "CPUQuota": "cpu.max",
}

// resettable are what systemctl set-property resets with an empty value,
// and the kernel's defaults: an empty set of CPUs or nodes is what the
// cgroup above has.
var resettable = map[string]config.CgroupSetting{
	"CPUWeight":          {File: "cpu.weight", Value: "100"},
	"IOWeight":           {File: "io.weight", Value: "default 100"},
	"AllowedCPUs":        {File: "cpuset.cpus", Value: "\n"},
	"AllowedMemoryNodes": {File: "cpuset.mems", Value: "\n"},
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
