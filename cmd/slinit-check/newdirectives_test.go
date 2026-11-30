package main

import (
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestCheckJobTimeoutAction(t *testing.T) {
	for _, c := range []struct {
		desc config.ServiceDescription
		want int
	}{
		{config.ServiceDescription{}, 0},
		{config.ServiceDescription{JobTimeoutAction: service.ActionReboot}, 1},
		{config.ServiceDescription{JobTimeoutAction: service.ActionReboot, JobTimeoutSec: time.Minute}, 0},
		{config.ServiceDescription{JobTimeoutAction: service.ActionReboot, JobRunningTimeoutSec: time.Minute}, 0},
		{config.ServiceDescription{JobTimeoutAction: service.ActionReboot, JobTimeoutSec: time.Minute, JobTimeoutRebootArgument: "x"}, 0},
		{config.ServiceDescription{JobTimeoutAction: service.ActionPoweroff, JobTimeoutSec: time.Minute, JobTimeoutRebootArgument: "x"}, 1},
		{config.ServiceDescription{JobTimeoutRebootArgument: "x"}, 1},
	} {
		if got := checkJobTimeoutAction(&c.desc, "t"); got != c.want {
			t.Errorf("%v/%v/%q: %d warnings, want %d", c.desc.JobTimeoutAction, c.desc.JobTimeoutSec,
				c.desc.JobTimeoutRebootArgument, got, c.want)
		}
	}
}

func TestCheckPressureExport(t *testing.T) {
	yes := service.PressureExportYes
	for _, c := range []struct {
		desc config.ServiceDescription
		want int
	}{
		{config.ServiceDescription{}, 0},
		{config.ServiceDescription{MemoryPressureExport: yes}, 1},
		{config.ServiceDescription{CPUPressureExport: yes, Slice: "system.slice"}, 0},
		{config.ServiceDescription{IOPressureExport: yes, CgroupPath: "/sys/fs/cgroup/web"}, 0},
		{config.ServiceDescription{MemoryPressureExport: yes, CgroupPath: "/sys/fs/cgroup/"}, 1},
		{config.ServiceDescription{MemoryPressureExport: yes, CgroupPath: "/sys/fs/cgroup/apps.slice"}, 1},
		{config.ServiceDescription{MemoryPressureExport: service.PressureExportNo}, 0}, // /dev/null needs no cgroup
	} {
		if got := checkPressureExport(&c.desc, "t"); got != c.want {
			t.Errorf("%q/%q: %d warnings, want %d", c.desc.CgroupPath, c.desc.Slice, got, c.want)
		}
	}
}
