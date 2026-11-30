package main

import (
	"fmt"
	"io"
	"net"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/process"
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
	lines, err := runProperties(props, true, notes)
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
	if len(desc.CgroupSettings) == 0 {
		return nil, fmt.Errorf("the properties make no cgroup setting")
	}
	return desc.CgroupSettings, nil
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
		err := process.WriteCgroupSetting(path, process.CgroupSetting{File: s.File, Value: s.Value, Device: s.Device})
		if err != nil {
			fmt.Fprintf(w, "slinitctl: set-property %s: %v\n", name, err)
			if first == nil {
				first = err
			}
		}
	}
	return first
}
