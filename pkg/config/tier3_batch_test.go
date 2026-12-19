package config

import (
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestParseJobRunningTimeoutSec(t *testing.T) {
	desc, err := parseServiceContent("type = process\ncommand = /bin/true\njob-running-timeout-sec = 5\n", "p")
	if err != nil {
		t.Fatal(err)
	}
	if desc.JobRunningTimeoutSec != 5*time.Second || desc.JobTimeoutSec != 0 {
		t.Errorf("got running %v job %v", desc.JobRunningTimeoutSec, desc.JobTimeoutSec)
	}
	if _, err := parseServiceContent("type = process\ncommand = /bin/true\njob-running-timeout-sec = -1s\n", ""); err == nil ||
		!strings.Contains(err.Error(), "job-running-timeout-sec") {
		t.Errorf("negative: %v", err)
	}
}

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

// run-as takes a templated service's argument (user@1000 runs as 1000)
// and nothing else from the environment; an argument that would choose
// the group is refused.
func TestRunAsTemplateArgument(t *testing.T) {
	t.Setenv("WHO", "root")
	arg := func(s string) *string { return &s }
	for _, tc := range []struct {
		value string
		arg   *string
		want  string
		err   bool
	}{
		{value: "$1", arg: arg("1000"), want: "1000"},
		{value: "${1}:audio", arg: arg("1000"), want: "1000:audio"},
		{value: "$1", arg: arg("1000:0"), err: true},
		{value: "$1", arg: nil, want: "$1"},
		{value: "$WHO", arg: arg("1000"), want: "$WHO"},
		{value: "nobody", arg: arg("x:y"), want: "nobody"},
		{value: "$1", arg: arg(""), err: true},
		{value: "$1", arg: arg("  "), err: true},
		{value: "$$1", arg: arg("5"), want: "$$1"},
		{value: "${1}x$1", arg: arg("7"), want: "7x7"},
	} {
		text := "type = process\ncommand = /bin/true\nrun-as = " + tc.value + "\n"
		var desc *ServiceDescription
		var err error
		if tc.arg == nil {
			desc, err = Parse(strings.NewReader(text), "svc", "test")
		} else {
			desc, err = ParseWithArg(strings.NewReader(text), "svc@"+*tc.arg, "test", *tc.arg)
		}
		if tc.err {
			if err == nil {
				t.Errorf("%q with %v: accepted", tc.value, *tc.arg)
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", tc.value, err)
			continue
		}
		if desc.RunAs != tc.want {
			t.Errorf("%q: RunAs %q, want %q", tc.value, desc.RunAs, tc.want)
		}
	}
}

func TestParseDelegateSubgroup(t *testing.T) {
	desc, err := parseServiceContent("type = process\ncommand = /bin/true\ndelegate = yes\ndelegate-subgroup = supervisor\n", "p")
	if err != nil {
		t.Fatal(err)
	}
	if desc.DelegateSubgroup != "supervisor" || !desc.Delegate {
		t.Errorf("got %q %v", desc.DelegateSubgroup, desc.Delegate)
	}
	for _, bad := range []string{"a/b", ".control", "cgroup.procs", "memory.max", "_x"} {
		if _, err := parseServiceContent("type = process\ncommand = /bin/true\ndelegate-subgroup = "+bad+"\n", "p"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParseMountAPIVFS(t *testing.T) {
	desc, err := parseServiceContent("type = process\ncommand = /bin/true\nchroot = /srv/j\nmount-api-vfs = yes\n", "p")
	if err != nil || !desc.MountAPIVFS {
		t.Fatalf("%v %v", desc, err)
	}
	if _, err := parseServiceContent("type = process\ncommand = /bin/true\nmount-api-vfs = maybe\n", "p"); err == nil {
		t.Error("a bad boolean was accepted")
	}
}

func TestParsePrivatePIDs(t *testing.T) {
	desc, err := parseServiceContent("type = process\ncommand = /bin/true\nprivate-pids = yes\n", "p")
	if err != nil || !desc.PrivatePIDs || desc.NamespacePID {
		t.Fatalf("%+v %v", desc.PrivatePIDs, err)
	}
}

// private-pids reaches the record of both types that have it: a scripted
// service used to be loaded without it, and without a word.
func TestPrivatePIDsApplied(t *testing.T) {
	dir := t.TempDir()
	for _, typ := range []string{"process", "scripted"} {
		writeServiceFile(t, dir, "pp-"+typ, "type = "+typ+"\ncommand = /bin/true\nprivate-pids = yes\n")
	}
	set := service.NewServiceSet(&testReloadLogger{})
	dl := NewDirLoader(set, []string{dir})
	set.SetLoader(dl)
	for _, typ := range []string{"process", "scripted"} {
		svc, err := dl.LoadService("pp-" + typ)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(service.RenderShow(svc), "PrivatePIDs=yes\n") {
			t.Errorf("type = %s: private-pids not applied", typ)
		}
	}
}
