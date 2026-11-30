package config

import (
	"reflect"
	"strings"
	"testing"
)

func TestStartupCgroupDirectives(t *testing.T) {
	desc, err := Parse(strings.NewReader(`type = process
command = /bin/true
startup-cpu-weight = 20
startup-io-weight = 030
startup-memory-high = 1G
startup-memory-low = 0
startup-memory-max = max
startup-swap-max = 0
startup-cpu-weight = 25
`), "s", "s")
	if err != nil {
		t.Fatal(err)
	}
	want := []CgroupSetting{
		{File: "io.weight", Value: "30"}, // as the kernel prints it: the boot's end compares
		{File: "memory.high", Value: "1G"},
		{File: "memory.low", Value: "0"},
		{File: "memory.max", Value: "max"},
		{File: "memory.swap.max", Value: "0"},
		{File: "cpu.weight", Value: "25"}, // the later line replaces the earlier
	}
	if !reflect.DeepEqual(desc.StartupCgroups, want) {
		t.Errorf("StartupCgroups = %v, want %v", desc.StartupCgroups, want)
	}
	for _, bad := range []string{"startup-cpu-weight = 0", "startup-io-weight = 10001", "startup-cpu-weight = idle", "startup-memory-high ="} {
		if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+bad+"\n"), "s", "s"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}
