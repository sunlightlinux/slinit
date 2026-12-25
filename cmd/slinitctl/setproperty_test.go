package main

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

func TestSetPropertySettings(t *testing.T) {
	got, err := setPropertySettings([]string{"MemoryMax=1G", "cgroup-pids-max=10", "IOReadBandwidthMax=/dev/sda 10M"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []config.CgroupSetting{
		{File: "memory.max", Value: "1073741824"},
		{File: "pids.max", Value: "10"},
		{File: "io.max", Value: "rbps=10000000", Device: "/dev/sda"},
	} {
		if !slices.Contains(got, want) {
			t.Errorf("settings %+v lack %+v", got, want)
		}
	}
	for _, bad := range [][]string{{"Nice=5"}, {"restart=always"}, {"NoExecPaths=/"}} {
		if _, err := setPropertySettings(bad, io.Discard); err == nil {
			t.Errorf("%q accepted for a running service", bad)
		}
	}
}

// A service without a cgroup of its own is refused: the shared cgroup
// would cap every service in it. One with a slice reports ControlGroup.
func TestSetPropertyNeedsOwnCgroup(t *testing.T) {
	set, conn := editTestDaemon(t)
	addEditTestService(set, "shared", t.TempDir())
	err := cmdSetProperty(io.Discard, conn, []string{"shared", "MemoryMax=1G"})
	if err == nil || !strings.Contains(err.Error(), "no cgroup of its own") {
		t.Errorf("shared cgroup: %v", err)
	}
	addEditTestService(set, "own", t.TempDir())
	set.FindService("own", false).Record().SetSlice("test.slice")
	h, err := loadServiceHandle(conn, "own")
	if err != nil {
		t.Fatal(err)
	}
	if cg := fetchShowKeys(conn, h, "ControlGroup")["ControlGroup"]; cg != "/test.slice/own" {
		t.Errorf("ControlGroup = %q", cg)
	}
}

func TestSetPropertyLiftAndEmpty(t *testing.T) {
	got, err := setPropertySettings([]string{"MemoryMax=infinity", "CPUQuota=", "TasksMax=50", "CPUWeight=", "AllowedCPUs="}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []config.CgroupSetting{{File: "memory.max", Value: "max"}, {File: "cpu.max", Value: "max"}, {File: "pids.max", Value: "50"},
		{File: "cpu.weight", Value: "100"}, {File: "cpuset.cpus", Value: "\n"}} {
		if !slices.Contains(got, want) {
			t.Errorf("settings %+v lack %+v", got, want)
		}
	}
	// The last value of a property wins, also when it lifts.
	for last, want := range map[string]string{"CPUWeight=": "100", "CPUWeight=60": "60"} {
		got, err := setPropertySettings([]string{"CPUWeight=", "CPUWeight=50", last}, io.Discard)
		if err != nil || len(got) == 0 || got[len(got)-1].Value != want {
			t.Errorf("CPUWeight= CPUWeight=50 %s: %+v, %v", last, got, err)
		}
	}
	for _, bad := range [][]string{{""}, {"=x"}, {"CPUWeight"}, {"AllowedCPUs"}, {"CPUQuota"}} {
		if _, err := setPropertySettings(bad, io.Discard); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// The last value given for a limit is the one written, whatever the names
// it was given under, and it alone: a limit that holds for a moment kills.
func TestSetPropertyLastWins(t *testing.T) {
	for _, c := range []struct {
		props string // by comma
		want  string // FILE=VALUE, by comma
	}{
		{"cgroup-memory-max=1G,MemoryMax=infinity", "memory.max=max"},
		{"MemoryMax=infinity,cgroup-memory-max=1G", "memory.max=1G"},
		{"MemoryMax=2G,cgroup-memory-max=1G", "memory.max=1G"},
		{"cgroup-memory-max=1G,MemoryMax=2K", "memory.max=2048"},
		{"cgroup-setting=memory.max 1G,MemoryMax=", "memory.max=max"},
		{"MemoryMax=1K,MemoryLimit=2K", "memory.max=2048"},
		{"MemoryLimit=2K,MemoryMax=1K", "memory.max=1024"},
		{"MemoryLimit=2K,MemoryMax=infinity", "memory.max=max"},
		{"cgroup-memory-low=1G,MemoryLow=0", "memory.low=0"},
		{"cgroup-swap-max=1G,MemorySwapMax=infinity,TasksMax=5", "memory.swap.max=max,pids.max=5"},
		{"cgroup-pids-max=5,TasksMax=infinity", "pids.max=max"},
		{"CPUShares=2048,CPUWeight=", "cpu.weight=100"},
		{"CPUWeight=50,CPUShares=1024", "cpu.weight=100"},
		{"CPUWeight=idle,cgroup-cpu-weight=7", "cpu.weight=7"},
		{"cgroup-cpu-weight=7,CPUWeight=idle", "cpu.idle=1"},
		{"CPUQuota=50%,CPUQuotaPeriodSec=10ms", "cpu.max=5000 10000"},
		{"CPUQuota=50%,CPUQuotaPeriodSec=10ms,cgroup-cpu-max=max", "cpu.max=max"},
		{"cgroup-cpu-max=1000 100000,CPUQuota=", "cpu.max=max"},
		{"CPUQuota=,CPUQuota=50%", "cpu.max=50000 100000"},
		{"cgroup-io-weight=30,IOWeight=", "io.weight=default 100"},
		{"IOWeight=40,cgroup-io-weight=default 30", "io.weight=default 30"},
		{"IOWeight=40,cgroup-io-device-weight=8:0 30", "io.weight=40,io.weight=8:0 30"},
		{"IOReadBandwidthMax=8:0 1K,cgroup-io-read-bandwidth-max=8:0 2K", "io.max=8:0 rbps=2000"},
		{"IOReadBandwidthMax=8:0 1K,cgroup-io-write-bandwidth-max=8:0 2K", "io.max=8:0 rbps=1000,io.max=8:0 wbps=2000"},
		{"cgroup-setting=io.max 8:0 rbps=1 wbps=2,IOReadBandwidthMax=8:0 infinity", "io.max=8:0 rbps=1 wbps=2,io.max=8:0 rbps=max"},
		// An empty one takes back every device, under both names.
		{"cgroup-io-read-bandwidth-max=8:0 1K,IOReadBandwidthMax=,TasksMax=5", "pids.max=5"},
		{"IOReadBandwidthMax=8:0 1K,IOReadBandwidthMax=8:16 1K,IOReadBandwidthMax=,IOReadBandwidthMax=8:0 2K", "io.max=8:0 rbps=2000"},
		{"IOWriteBandwidthMax=8:0 1K,IOReadBandwidthMax=", "io.max=8:0 wbps=1000"},
		{"cgroup-setting=io.max 8:0 rbps=1 wbps=2,IOReadBandwidthMax=", "io.max=8:0 wbps=2"},
		{"IOWeight=40,cgroup-io-device-weight=8:0 30,IODeviceWeight=", "io.weight=40"},
		{"cgroup-io-device-latency-target=8:0 20ms,IODeviceLatencyTargetSec=,CPUWeight=5", "cpu.weight=5"},
		// A list adds up under its own name; an empty one starts again.
		{"AllowedCPUs=0,AllowedCPUs=2", "cpuset.cpus=0,2"},
		{"AllowedCPUs=0,AllowedCPUs=,AllowedCPUs=2", "cpuset.cpus=2"},
		{"AllowedCPUs=0,cgroup-cpuset-cpus=1,AllowedCPUs=2", "cpuset.cpus=2"},
		{"cgroup-cpuset-cpus=1,AllowedCPUs=", "cpuset.cpus=\n"},
	} {
		got, err := setPropertySettings(strings.Split(c.props, ","), io.Discard)
		var s []string
		for _, g := range got {
			s = append(s, g.File+"="+strings.TrimPrefix(g.Device+" "+g.Value, " "))
		}
		if err != nil || strings.Join(s, ",") != c.want {
			t.Errorf("%s: %q, %v; want %q", c.props, s, err, c.want)
		}
	}
	// One of them refused, all are: nothing says the others were set.
	for _, bad := range []string{"MemoryMax=abc", "CPUWeight=60,MemoryMax=abc", "CPUWeight=60,IOReadBandwidthMax=sda x", "CPUQuotaPeriodSec=10ms,TasksMax=5",
		// also one that a later or an earlier value would hide
		"MemoryMax=1G,MemoryMax=abc", "MemoryMax=abc,MemoryMax=1G", "MemoryMax=abc,cgroup-memory-max=1G", "CPUQuota=50%,CPUQuota=abc",
		"CPUQuota=50%,CPUQuotaPeriodSec=abc", "AllowedCPUs=0,AllowedCPUs=abc", "AllowedCPUs=x,cgroup-cpuset-cpus=1",
		"cgroup-io-read-bandwidth-max=8:0 1K,IOReadBandwidthMax=", "IOReadBandwidthMax=8:0 1K,IOReadBandwidthMax=", "IOReadBandwidthMax="} {
		if got, err := setPropertySettings(strings.Split(bad, ","), io.Discard); err == nil {
			t.Errorf("%s: accepted: %+v", bad, got)
		}
	}
}
