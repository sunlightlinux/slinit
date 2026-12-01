package power

import (
	"os"
	"path/filepath"
	"testing"
)

// sysfs builds power supplies under a root as the kernel lays them out:
// /sys/class/power_supply/<name> a link to the device under its parent.
type sysfs struct {
	t    *testing.T
	root string
}

func (s sysfs) write(p, v string) {
	s.t.Helper()
	full := filepath.Join(s.root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(v+"\n"), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

func (s sysfs) link(target, p string) {
	s.t.Helper()
	full := filepath.Join(s.root, p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(s.root, target), full); err != nil {
		s.t.Fatal(err)
	}
}

// supply adds a power supply of the device at parent with attributes.
func (s sysfs) supply(parent, name string, attrs map[string]string) {
	dev := parent + "/power_supply/" + name
	s.write(parent+"/uevent", "")
	s.write(dev+"/uevent", "")
	for k, v := range attrs {
		s.write(dev+"/"+k, v)
	}
	s.link(dev, "/sys/class/power_supply/"+name)
}

// port adds a USB type-C port under parent with a power role.
func (s sysfs) port(parent, name, role string) {
	dev := parent + "/typec/" + name
	s.write(dev+"/power_role", role)
	s.link(dev, "/sys/class/typec/"+name)
}

func TestOnAC(t *testing.T) {
	bat := map[string]string{"type": "Battery", "present": "1", "status": "Discharging", "capacity": "50"}
	for _, tc := range []struct {
		name  string
		setup func(s sysfs)
		want  bool
	}{
		{"nothing at all", func(sysfs) {}, true},
		{"mains online", func(s sysfs) {
			s.supply("/sys/devices/ac", "AC", map[string]string{"type": "Mains", "online": "1"})
			s.supply("/sys/devices/bat", "BAT0", bat)
		}, true},
		{"online 2 counts", func(s sysfs) {
			s.supply("/sys/devices/ac", "AC", map[string]string{"type": "Mains", "online": "2"})
			s.supply("/sys/devices/bat", "BAT0", bat)
		}, true},
		{"discharging, mains offline", func(s sysfs) {
			s.supply("/sys/devices/ac", "AC", map[string]string{"type": "Mains", "online": "0"})
			s.supply("/sys/devices/bat", "BAT0", bat)
		}, false},
		{"battery full, nothing online", func(s sysfs) {
			s.supply("/sys/devices/bat", "BAT0", map[string]string{"type": "Battery", "present": "1", "status": "Full"})
		}, true},
		{"battery not present", func(s sysfs) {
			s.supply("/sys/devices/bat", "BAT0", map[string]string{"type": "Battery", "present": "0", "status": "Discharging"})
		}, true},
		{"battery with no status: discharging", func(s sysfs) {
			s.supply("/sys/devices/bat", "BAT0", map[string]string{"type": "Battery"})
		}, false},
		{"a mouse's battery", func(s sysfs) {
			s.supply("/sys/devices/hid", "hidpp_battery_0", map[string]string{"type": "Battery", "scope": "Device",
				"status": "Discharging"})
		}, true},
		{"USB charger, no type-C port: a sink", func(s sysfs) {
			s.supply("/sys/devices/usb", "ucsi", map[string]string{"type": "USB", "online": "1"})
			s.supply("/sys/devices/bat", "BAT0", bat)
		}, true},
		{"USB port in sink mode", func(s sysfs) {
			s.supply("/sys/devices/usb", "ucsi", map[string]string{"type": "USB", "online": "1"})
			s.port("/sys/devices/usb", "port0", "source [sink]")
			s.supply("/sys/devices/bat", "BAT0", bat)
		}, true},
		{"USB port in source mode: the machine feeds it", func(s sysfs) {
			s.supply("/sys/devices/usb", "ucsi", map[string]string{"type": "USB", "online": "1"})
			s.port("/sys/devices/usb", "port0", "[source] sink")
			s.supply("/sys/devices/bat", "BAT0", bat)
		}, false},
		{"another device's port does not count", func(s sysfs) {
			s.supply("/sys/devices/usb", "ucsi", map[string]string{"type": "USB", "online": "1"})
			s.port("/sys/devices/other", "port1", "[source] sink")
			s.supply("/sys/devices/bat", "BAT0", bat)
		}, true},
		{"online unreadable: ignored", func(s sysfs) {
			s.supply("/sys/devices/ac", "AC", map[string]string{"type": "Mains", "online": "x"})
			s.supply("/sys/devices/bat", "BAT0", bat)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sysfs{t, t.TempDir()}
			tc.setup(s)
			if got := OnAC(s.root); got != tc.want {
				t.Errorf("OnAC = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDischargingAndLow(t *testing.T) {
	low := func(c string) map[string]string {
		return map[string]string{"type": "Battery", "present": "1", "status": "Discharging", "capacity": c}
	}
	for _, tc := range []struct {
		name  string
		setup func(s sysfs)
		want  bool
	}{
		{"low", func(s sysfs) { s.supply("/sys/devices/b", "BAT0", low("5")) }, true},
		{"above the threshold", func(s sysfs) { s.supply("/sys/devices/b", "BAT0", low("6")) }, false},
		{"on AC", func(s sysfs) {
			s.supply("/sys/devices/b", "BAT0", low("3"))
			s.supply("/sys/devices/ac", "AC", map[string]string{"type": "Mains", "online": "1"})
		}, false},
		{"one charged battery is enough", func(s sysfs) {
			s.supply("/sys/devices/b", "BAT0", low("3"))
			s.supply("/sys/devices/c", "BAT1", low("80"))
		}, false},
		{"capacity unreadable", func(s sysfs) {
			s.supply("/sys/devices/b", "BAT0", low("3"))
			s.supply("/sys/devices/c", "BAT1", low("x"))
		}, false},
		// Only the machine's batteries count: a mouse's at 50% does not
		// make a machine at 3% "not low".
		{"a mouse's battery does not count", func(s sysfs) {
			s.supply("/sys/devices/b", "BAT0", low("3"))
			m := low("50")
			m["scope"] = "Device"
			s.supply("/sys/devices/h", "hid", m)
		}, true},
		{"no battery", func(sysfs) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := sysfs{t, t.TempDir()}
			tc.setup(s)
			if got := DischargingAndLow(s.root); got != tc.want {
				t.Errorf("DischargingAndLow = %v, want %v", got, tc.want)
			}
		})
	}
}
