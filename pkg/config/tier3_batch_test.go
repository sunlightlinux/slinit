package config

import (
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestParseJobTimeoutSec(t *testing.T) {
	desc, err := parseServiceContent(`
type = process
command = /bin/true
job-timeout-sec = 90s
`, "job-timeout-probe")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if desc.JobTimeoutSec != 90*time.Second {
		t.Errorf("JobTimeoutSec: got %v, want 90s", desc.JobTimeoutSec)
	}
	if _, err := parseServiceContent(`
type = process
command = /bin/true
job-timeout-sec = -5s
`, ""); err == nil {
		t.Error("negative job-timeout-sec must be rejected")
	}
}

func TestParseEnvGenerator(t *testing.T) {
	desc, err := parseServiceContent(`
type = process
command = /bin/true
env-generator = /usr/local/bin/my-env-gen
`, "env-gen-probe")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if desc.EnvGenerator != "/usr/local/bin/my-env-gen" {
		t.Errorf("EnvGenerator: got %q, want /usr/local/bin/my-env-gen", desc.EnvGenerator)
	}
}

func TestParseSlice(t *testing.T) {
	desc, err := parseServiceContent(`
type = process
command = /bin/true
slice = system.slice
`, "slice-probe")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if desc.Slice != "system.slice" {
		t.Errorf("Slice: got %q, want system.slice", desc.Slice)
	}
}

func TestParseJobTimeoutAction(t *testing.T) {
	desc, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\njob-timeout-sec = 30s\n"+
		"job-timeout-action = reboot\njob-timeout-reboot-argument = fw-update\n"), "svc", "test")
	if err != nil {
		t.Fatal(err)
	}
	if desc.JobTimeoutAction != service.ActionReboot || desc.JobTimeoutRebootArgument != "fw-update" {
		t.Errorf("got %v %q", desc.JobTimeoutAction, desc.JobTimeoutRebootArgument)
	}
	if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\njob-timeout-action = explode\n"), "svc", "test"); err == nil ||
		!strings.Contains(err.Error(), "job-timeout-action") {
		t.Errorf("bad action: %v", err)
	}
}

func TestParseReloadPropagation(t *testing.T) {
	desc, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+
		"propagates-reload-to: cache\npropagates-reload-to: cdn\npropagates-reload-to: cache\n"+
		"reload-propagated-from: nginx\n"), "svc", "test")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(desc.PropagatesReloadTo, " ") != "cache cdn" || strings.Join(desc.ReloadPropagatedFrom, " ") != "nginx" {
		t.Errorf("got %q %q", desc.PropagatesReloadTo, desc.ReloadPropagatedFrom)
	}
	if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\npropagates-reload-to: ../x\n"), "svc", "test"); err == nil {
		t.Error("a bad name was accepted")
	}
}

func TestParseStopPropagation(t *testing.T) {
	desc, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\n"+
		"propagates-stop-to: worker\npropagates-stop-to: cache\npropagates-stop-to: worker\n"+
		"stop-propagated-from = db\n"), "svc", "test")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(desc.PropagatesStopTo, " ") != "worker cache" || strings.Join(desc.StopPropagatedFrom, " ") != "db" {
		t.Errorf("got %q %q", desc.PropagatesStopTo, desc.StopPropagatedFrom)
	}
	if _, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\nstop-propagated-from: ../x\n"), "svc", "test"); err == nil {
		t.Error("a bad name was accepted")
	}
}

func TestParseOnSuccess(t *testing.T) {
	desc, err := Parse(strings.NewReader("type = process\ncommand = /bin/true\non-success: next\non-success: report\n"), "svc", "test")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(desc.OnSuccess, " ") != "next report" || len(desc.OnFailure) != 0 {
		t.Errorf("got %q (on-failure %q)", desc.OnSuccess, desc.OnFailure)
	}
}
