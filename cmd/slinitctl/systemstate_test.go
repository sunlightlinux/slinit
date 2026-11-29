package main

import (
	"testing"
	"time"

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
		// The boot service failed to start: not "starting", or --wait
		// waits for ever on the boot it should report.
		{"boot failed", 0, []control.SvcInfoEntry5{entry("boot", service.StateStopped, service.StateStopped, service.ReasonDepFailed), bad}, "degraded"},
	} {
		got, failed, err := classifySystem(control.BootTimeInfo{BootSvcName: "boot", BootReadyNs: c.ready}, c.svcs)
		if err != nil || got != c.want {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
		if c.name == "a failure" && (len(failed) != 1 || failed[0] != "web") {
			t.Errorf("%s: failed %v, want [web]", c.name, failed)
		}
	}
}

// End to end against the daemon's real control server: starting until
// the boot service has started, running after.
func TestSystemStateOverTheWire(t *testing.T) {
	set, conn := editTestDaemon(t)
	addEditTestService(set, "boot", t.TempDir())
	set.SetBootServiceName("boot")
	if state, _, err := systemState(conn); err != nil || state != "starting" {
		t.Fatalf("before the boot service started: %q, %v", state, err)
	}
	set.StartService(set.FindService("boot", false))
	deadline := time.Now().Add(2 * time.Second)
	for {
		state, _, err := systemState(conn)
		if err != nil {
			t.Fatal(err)
		}
		if state == "running" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("after the boot service started: %q, want running", state)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
