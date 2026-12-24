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
