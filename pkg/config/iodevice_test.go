package config

import (
	"slices"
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
		{"cgroup-io-read-bandwidth-max", "/dev/sda 2KB", CgroupSetting{File: "io.max", Value: "rbps=2000", Device: "/dev/sda"}},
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
		{"cgroup-io-read-bandwidth-max", "/dev/sda 1.5"},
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
