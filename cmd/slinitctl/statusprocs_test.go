package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// fakeProc makes procRoot/<pid>/{stat,cmdline} for pid -> ppid.
func fakeProc(t *testing.T, procs map[int]int) string {
	t.Helper()
	root := t.TempDir()
	for pid, ppid := range procs {
		d := filepath.Join(root, itoa(pid))
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		// A comm with a space and a ')' must not shift the fields.
		stat := itoa(pid) + " (we) ird) S " + itoa(ppid) + " 1 1 0\n"
		os.WriteFile(filepath.Join(d, "stat"), []byte(stat), 0o644)
		os.WriteFile(filepath.Join(d, "cmdline"), []byte("cmd-"+itoa(pid)+"\x00arg\x00"), 0o644)
	}
	return root
}

func itoa(n int) string { return strconv.Itoa(n) }

// Without a cgroup of its own, status lists the main process and its
// descendants, not the shared cgroup (for a user instance it listed the
// whole login session).
func TestPrintProcessesWithoutOwnCgroup(t *testing.T) {
	proc := fakeProc(t, map[int]int{100: 1, 101: 100, 102: 101, 200: 1, 201: 200})
	var b strings.Builder
	printProcesses(&b, 100, "", t.TempDir(), proc)
	out := b.String()
	for _, want := range []string{"Processes:", "100 cmd-100 arg", "101 cmd-101 arg", "102 cmd-102 arg"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "cmd-200") || strings.Contains(out, "cmd-201") {
		t.Errorf("an unrelated process listed:\n%s", out)
	}
}

// With one, every process in it, a daemon that left the tree included.
func TestPrintProcessesOwnCgroup(t *testing.T) {
	proc := fakeProc(t, map[int]int{100: 1, 300: 1})
	cg := t.TempDir()
	os.MkdirAll(filepath.Join(cg, "system.slice", "a"), 0o755)
	os.WriteFile(filepath.Join(cg, "system.slice", "a", "cgroup.procs"), []byte("100\n300\n"), 0o644)
	var b strings.Builder
	printProcesses(&b, 100, "/system.slice/a", cg, proc)
	out := b.String()
	if !strings.Contains(out, "CGroup: /system.slice/a") || !strings.Contains(out, "300 cmd-300") {
		t.Errorf("cgroup listing:\n%s", out)
	}
}

func TestDescendantsOfAGoneProcess(t *testing.T) {
	if got := descendants(999, fakeProc(t, map[int]int{100: 1})); got != nil {
		t.Errorf("got %v for a pid that is gone", got)
	}
}

func TestLastLinesAndPrintable(t *testing.T) {
	got := lastLines([]byte("a\nb\nc\nd\n"), 2)
	if strings.Join(got, ",") != "c,d" {
		t.Errorf("lastLines = %q", got)
	}
	if p := printable("ok\x1b[2Jx\tz"); p != "ok?[2Jx\tz" {
		t.Errorf("printable = %q", p)
	}
}

// status with no service: the system's state, the failed services, the
// counts and the boot.
func TestPrintOverview(t *testing.T) {
	boot := control.BootTimeInfo{BootStartNs: 1e9, BootReadyNs: 1.25e9, BootSvcName: "boot"}
	svcs := []control.SvcInfoEntry5{
		{Name: "boot", Status: control.ServiceStatusInfo5{State: service.StateStarted, TargetState: service.StateStarted}},
		{Name: "a", Status: control.ServiceStatusInfo5{State: service.StateStarted, TargetState: service.StateStarted}},
		{Name: "b", Status: control.ServiceStatusInfo5{State: service.StateStopped}},
	}
	var b strings.Builder
	printOverview(&b, boot, svcs)
	out := b.String()
	for _, want := range []string{"State: running", "Services: 3 loaded, 2 started", "Boot: boot reached in 250ms"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Failed") {
		t.Errorf("no failure, but:\n%s", out)
	}
}

// A delegated service holds no process at its top: the user instance
// sits in init.scope and its services in slices. The whole subtree is
// listed.
func TestPrintProcessesCgroupSubtree(t *testing.T) {
	proc := fakeProc(t, map[int]int{100: 1, 300: 100})
	cg := t.TempDir()
	top := filepath.Join(cg, "user.slice", "user-manager@1000")
	os.MkdirAll(filepath.Join(top, "init.scope"), 0o755)
	os.MkdirAll(filepath.Join(top, "app.slice", "foo"), 0o755)
	os.WriteFile(filepath.Join(top, "cgroup.procs"), nil, 0o644)
	os.WriteFile(filepath.Join(top, "init.scope", "cgroup.procs"), []byte("100\n"), 0o644)
	os.WriteFile(filepath.Join(top, "app.slice", "foo", "cgroup.procs"), []byte("300\n"), 0o644)
	var b strings.Builder
	printProcesses(&b, 100, "/user.slice/user-manager@1000", cg, proc)
	out := b.String()
	if !strings.Contains(out, "CGroup: /user.slice/user-manager@1000") || !strings.Contains(out, "100 cmd-100") || !strings.Contains(out, "300 cmd-300") {
		t.Errorf("subtree not listed:\n%s", out)
	}
}
