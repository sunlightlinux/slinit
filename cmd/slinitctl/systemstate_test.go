package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestClassifySystem(t *testing.T) {
	entry := func(name string, st, target service.ServiceState, reason service.StoppedReason) control.SvcInfoEntry5 {
		return control.SvcInfoEntry5{Name: name, Status: control.ServiceStatusInfo5{
			State: st, TargetState: target, StopReason: uint8(reason)}}
	}
	up := entry("boot", service.StateStarted, service.StateStarted, service.ReasonNormal)
	ok := entry("sshd", service.StateStarted, service.StateStarted, service.ReasonNormal)
	bad := entry("web", service.StateStopped, service.StateStopped, service.ReasonFailed)

	for _, c := range []struct {
		name  string
		ready int64
		svcs  []control.SvcInfoEntry5
		want  string
	}{
		{"booting", 0, []control.SvcInfoEntry5{entry("boot", service.StateStarting, service.StateStarted, service.ReasonNormal)}, "starting"},
		{"up", 1, []control.SvcInfoEntry5{up, ok}, "running"},
		{"a failure", 1, []control.SvcInfoEntry5{up, ok, bad}, "degraded"},
		{"shutting down", 1, []control.SvcInfoEntry5{entry("boot", service.StateStopping, service.StateStopped, service.ReasonNormal), ok}, "stopping"},
		{"shutting down before stopping", 1, []control.SvcInfoEntry5{entry("boot", service.StateStarted, service.StateStopped, service.ReasonNormal)}, "stopping"},
	} {
		got, failed, err := classifySystem(control.BootTimeInfo{BootSvcName: "boot", BootReadyNs: c.ready}, c.svcs)
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
		if c.want == "degraded" && (len(failed) != 1 || failed[0] != "web") {
			t.Errorf("%s: failed %v, want [web]", c.name, failed)
		}
	}
}

// End to end against the daemon's real control server: a set with no
// boot service that has started reads as starting, then running.
func TestSystemStateOverTheWire(t *testing.T) {
	_, conn := editTestDaemon(t)
	state, _, err := systemState(conn)
	if err != nil {
		t.Fatal(err)
	}
	if state != "starting" && state != "running" {
		t.Errorf("state %q", state)
	}
}
