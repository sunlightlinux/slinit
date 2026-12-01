// Package power answers whether the machine runs on external power, and
// whether its battery is discharging and low, as systemd does
// (src/shared/battery-util.c: on_ac_power, battery_is_discharging_and_low),
// from /sys/class/power_supply. condition-ac-power, slinit-logind's
// OnExternalPower and HibernateOnACPower=, and slinit-ac-power all ask
// here, so they agree with each other and with systemd.
package power

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// LowCapacity is BATTERY_LOW_CAPACITY_LEVEL: a battery at or below this
// percentage is low.
const LowCapacity = 5

func supplyDir(root string) string { return filepath.Join(root, "/sys/class/power_supply") }

// attr reads a sysfs attribute as systemd's device_get_sysattr_safe_string
// does: the value without its trailing newline.
func attr(dev, name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(dev, name))
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(b), "\n"), nil
}

func parseBool(s string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "yes", "y", "true", "t", "on":
		return true, true
	case "0", "no", "n", "false", "f", "off":
		return false, true
	}
	return false, false
}

// supplies lists the power supply devices, sorted by name.
func supplies(root string) []string {
	ents, err := os.ReadDir(supplyDir(root))
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(ents))
	for _, e := range ents {
		out = append(out, filepath.Join(supplyDir(root), e.Name()))
	}
	return out
}

// parentDevice is sd_device_get_parent: the nearest directory above the
// device that is a device itself (has a uevent).
func parentDevice(dev string) (string, bool) {
	p, err := filepath.EvalSymlinks(dev)
	if err != nil {
		return "", false
	}
	for d := filepath.Dir(p); d != "/" && d != "." && strings.Contains(d, "/sys/"); d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "uevent")); err == nil {
			return d, true
		}
	}
	return "", false
}

// isPowerSink is device_is_power_sink: whether a USB power supply draws
// power, from the power_role of the USB type-C ports under its parent; a
// port in source mode means the machine feeds the other side. With no
// port in source mode it is a sink.
func isPowerSink(root, dev string) (bool, bool) {
	parent, ok := parentDevice(dev)
	if !ok {
		return false, false
	}
	ports, _ := os.ReadDir(filepath.Join(root, "/sys/class/typec"))
	foundSource, foundSink := false, false
	for _, e := range ports {
		p, err := filepath.EvalSymlinks(filepath.Join(root, "/sys/class/typec", e.Name()))
		if err != nil || (p != parent && !strings.HasPrefix(p, parent+"/")) {
			continue
		}
		role, err := attr(p, "power_role")
		if err != nil {
			continue
		}
		switch {
		case strings.Contains(role, "[source]"):
			foundSource = true
		case strings.Contains(role, "[sink]"):
			foundSink = true
		}
	}
	return foundSink || !foundSource, true
}

// batteryIsDischarging is battery_is_discharging.
func batteryIsDischarging(dev string) bool {
	if scope, err := attr(dev, "scope"); err == nil && scope == "Device" {
		return false // a device's battery (a mouse's), not the machine's
	}
	if p, err := attr(dev, "present"); err == nil {
		if present, ok := parseBool(p); ok && !present {
			return false
		}
	}
	status, err := attr(dev, "status")
	if err != nil {
		return true
	}
	return status == "Discharging"
}

// OnAC is on_ac_power: true when an external power supply (any that is
// not a battery, a USB one only while it draws power) is online, false
// when none is and a battery is discharging, and true when there is
// neither: a machine with no battery is on mains. root is prepended to
// /sys ("" for the real one).
func OnAC(root string) bool {
	foundACOnline, foundDischarging := false, false
	for _, dev := range supplies(root) {
		typ, err := attr(dev, "type")
		if err != nil {
			continue
		}
		if typ == "USB" {
			if sink, ok := isPowerSink(root, dev); !ok || !sink {
				continue
			}
		}
		if typ == "Battery" {
			if batteryIsDischarging(dev) {
				foundDischarging = true
			}
			continue
		}
		v, err := attr(dev, "online")
		if err != nil {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 32)
		if err != nil {
			continue
		}
		if n > 0 {
			foundACOnline = true
		}
	}
	switch {
	case foundACOnline:
		return true
	case foundDischarging:
		return false
	}
	return true
}

// DischargingAndLow is battery_is_discharging_and_low: off external power,
// with a battery of the machine at or below LowCapacity and none above
// it. A battery whose capacity cannot be read makes it false.
func DischargingAndLow(root string) bool {
	if OnAC(root) {
		return false
	}
	unsure, foundLow := false, false
	for _, dev := range supplies(root) {
		if t, err := attr(dev, "type"); err != nil || t != "Battery" {
			continue
		}
		if p, err := attr(dev, "present"); err != nil || p != "1" {
			continue
		}
		if s, err := attr(dev, "scope"); err == nil && s == "Device" {
			continue
		}
		c, err := attr(dev, "capacity")
		level, perr := strconv.Atoi(strings.TrimSpace(c))
		if err != nil || perr != nil || level < 0 || level > 100 {
			unsure = true
			continue
		}
		if level > LowCapacity {
			return false
		}
		foundLow = true
	}
	if unsure {
		return false
	}
	return foundLow
}
