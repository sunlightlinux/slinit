package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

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

// Where the kernel lists the children of a process, those of all its threads
// are taken, and theirs; no other process is looked at.
func TestDescendantsAsTheKernelListsThem(t *testing.T) {
	proc := t.TempDir()
	for file, list := range map[string]string{
		"100/task/100/children": "104 101 ", "100/task/110/children": "103 ",
		"101/task/101/children": "102 ", "102/task/102/children": "",
		"103/task/103/children": "", "200/task/200/children": "201 ",
	} {
		f := filepath.Join(proc, file)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(list), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := descendants(100, proc); !slices.Equal(got, []int{100, 101, 102, 103, 104}) {
		t.Errorf("got %v", got)
	}
}

// The two ways agree on real processes.
func TestDescendantsOfARealProcess(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "sleep 1000 & (sleep 1000; true) & echo; wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if _, err := out.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	// The shell, its two children and the subshell's sleep.
	var got []int
	for end := time.Now().Add(20 * time.Second); len(got) != 4; time.Sleep(5 * time.Millisecond) {
		if got = descendants(cmd.Process.Pid, "/proc"); time.Now().After(end) {
			t.Fatalf("got %v, want 4 processes", got)
		}
	}
	byParent := childrenByParent("/proc")
	want := []int{cmd.Process.Pid}
	for i := 0; i < len(want); i++ {
		want = append(want, byParent[want[i]]...)
	}
	slices.Sort(want[1:])
	if !slices.Equal(got, want) {
		t.Errorf("got %v, by the parent links %v", got, want)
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
