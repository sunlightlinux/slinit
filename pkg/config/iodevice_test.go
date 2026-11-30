package config

import (
	"slices"
	"strconv"
	"testing"
)

func TestParseIODeviceSetting(t *testing.T) {
	cases := []struct {
		setting, value string
		want           CgroupSetting
	}{
		{"cgroup-io-read-bandwidth-max", "/dev/sda 10M", CgroupSetting{File: "io.max", Value: "rbps=10000000", Device: "/dev/sda"}},
		{"cgroup-io-write-bandwidth-max", "/var/lib/db 1G", CgroupSetting{File: "io.max", Value: "wbps=1000000000", Device: "/var/lib/db"}},
		{"cgroup-io-read-iops-max", "8:0 2K", CgroupSetting{File: "io.max", Value: "riops=2000", Device: "8:0"}},
		{"cgroup-io-write-iops-max", "/dev/nvme0n1 infinity", CgroupSetting{File: "io.max", Value: "wiops=max", Device: "/dev/nvme0n1"}},
		{"cgroup-io-device-weight", "/dev/sda 200", CgroupSetting{File: "io.weight", Value: "200", Device: "/dev/sda"}},
		{"cgroup-io-device-latency-target", "/dev/sda 25ms", CgroupSetting{File: "io.latency", Value: "target=25000", Device: "/dev/sda"}},
		{"cgroup-io-device-latency-target", "/dev/sda infinity", CgroupSetting{File: "io.latency", Value: "target=max", Device: "/dev/sda"}},
		{"cgroup-io-read-bandwidth-max", "/dev/sda 1.5M", CgroupSetting{File: "io.max", Value: "rbps=1500000", Device: "/dev/sda"}},
		{"cgroup-io-read-bandwidth-max", "/dev/sda 512B", CgroupSetting{File: "io.max", Value: "rbps=512", Device: "/dev/sda"}},
		{"cgroup-io-read-bandwidth-max", "/dev/sda 2.5", CgroupSetting{File: "io.max", Value: "rbps=2", Device: "/dev/sda"}},
	}
	for _, c := range cases {
		got, err := parseIODeviceSetting(c.setting, c.value)
		if err != nil || got != c.want {
			t.Errorf("%s = %q: %+v %v, want %+v", c.setting, c.value, got, err, c.want)
		}
	}
	for _, bad := range [][2]string{
		{"cgroup-io-read-bandwidth-max", "/dev/sda"},
		{"cgroup-io-read-bandwidth-max", "sda 1M"},
		{"cgroup-io-read-bandwidth-max", "/dev/../etc 1M"},
		{"cgroup-io-read-bandwidth-max", "/dev/sda 0"},
		{"cgroup-io-read-bandwidth-max", "/dev/sda 1X"},
		{"cgroup-io-read-bandwidth-max", "/dev/sda 10MB"},
		{"cgroup-io-read-bandwidth-max", "/dev/sda 0.5"},
		{"cgroup-io-read-bandwidth-max", "/dev/sda M"},
		{"cgroup-io-device-weight", "/dev/sda 0"},
		{"cgroup-io-device-weight", "/dev/sda 10001"},
		{"cgroup-io-device-latency-target", "/dev/sda soon"},
	} {
		if _, err := parseIODeviceSetting(bad[0], bad[1]); err == nil {
			t.Errorf("%s = %q accepted", bad[0], bad[1])
		}
	}
}

// The systemd directives map to the native settings and so to cgroup
// lines with the device left to resolve at start; an empty assignment
// resets the list.
func TestSystemdIODeviceDirectives(t *testing.T) {
	d := secLoad(t, "IOReadBandwidthMax=/dev/sda 10M\nIOReadBandwidthMax=\nIOReadBandwidthMax=/dev/sdb 5M\n"+
		"IODeviceWeight=/dev/sda 300\nIODeviceLatencyTargetSec=/dev/sda 10ms\nSlice=test.slice\n")
	for _, want := range []CgroupSetting{
		{File: "io.max", Value: "rbps=5000000", Device: "/dev/sdb"},
		{File: "io.weight", Value: "300", Device: "/dev/sda"},
		{File: "io.latency", Value: "target=10000", Device: "/dev/sda"},
	} {
		if !slices.Contains(d.CgroupSettings, want) {
			t.Errorf("CgroupSettings %+v lacks %+v", d.CgroupSettings, want)
		}
	}
	if slices.Contains(d.CgroupSettings, CgroupSetting{File: "io.max", Value: "rbps=10000000", Device: "/dev/sda"}) {
		t.Error("an empty IOReadBandwidthMax= did not reset the list")
	}
}

// Exact for every size: an 18-digit fraction of an exabyte is computed
// without overflowing, and a value past uint64 is refused.
func TestParseIOAmountExact(t *testing.T) {
	cases := map[string]string{
		"1.999999999999999999E": "1999999999999999999",
		"18E":                   "18000000000000000000",
		"1.5G":                  "1500000000",
		"0.5K":                  "500",
		"7":                     "7",
	}
	for in, want := range cases {
		if got, err := parseIOAmount(in); err != nil || got != want {
			t.Errorf("%s = %q %v, want %s", in, got, err, want)
		}
	}
	for _, bad := range []string{"19E", "-1M", "1e3", "1.M", ".5M", "0.0001K", "1/2M", "+5M"} {
		if got, err := parseIOAmount(bad); err == nil {
			t.Errorf("%q accepted as %s", bad, got)
		}
	}
}

func FuzzParseIOAmount(f *testing.F) {
	for _, s := range []string{"1.5G", "10M", "infinity", "512B", "1.999999999999999999E", "0.1K"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		v, err := parseIOAmount(s)
		if err != nil || v == "max" {
			return
		}
		if n, perr := strconv.ParseUint(v, 10, 64); perr != nil || n == 0 {
			t.Fatalf("%q gave %q", s, v)
		}
	})
}
