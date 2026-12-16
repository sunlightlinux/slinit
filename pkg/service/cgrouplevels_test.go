package service

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// The cgroups another service runs in are named as held; slices, and what
// runs nothing, are not.
func TestCgroupLevelsHeld(t *testing.T) {
	set, _ := newTestSet()
	set.SetDefaultCgroupPath("/sys/fs/cgroup/shared/")
	set.SetCgroupTop("/sys/fs/cgroup")

	upper := NewProcessService(set, "upper")
	upper.Record().SetCgroupPath("/sys/fs/cgroup/X/A/")
	set.AddService(upper)
	sliced := NewProcessService(set, "sliced")
	sliced.Record().SetSlice("system.slice")
	set.AddService(sliced)
	target := NewInternalService(set, "target")
	target.Record().SetCgroupPath("/sys/fs/cgroup/T")
	set.AddService(target)
	svc := NewProcessService(set, "svc")
	svc.Record().SetCgroupPath("/sys/fs/cgroup/X/A/svc")
	set.AddService(svc)

	var p process.ExecParams
	svc.Record().ApplyProcessAttrs(&p)
	for dir, want := range map[string]string{
		"/sys/fs/cgroup/X/A":                 "service 'upper'",
		"/sys/fs/cgroup/shared":              "", // nothing uses it
		"/sys/fs/cgroup/system.slice/sliced": "service 'sliced'",
		"/sys/fs/cgroup/system.slice":        "",
		"/sys/fs/cgroup/X":                   "",
		"/sys/fs/cgroup/T":                   "",
		"/sys/fs/cgroup/X/A/svc":             "", // its own
	} {
		if got := p.CgroupHeld(dir); got != want {
			t.Errorf("Held(%s) = %q, want %q", dir, got, want)
		}
	}
	if p.CgroupShared != "/sys/fs/cgroup/shared" {
		t.Errorf("CgroupShared = %q", p.CgroupShared)
	}
	if p.CgroupTop != "/sys/fs/cgroup" || p.CgroupInSlice {
		t.Errorf("cgroup = : top %q, in slice %v", p.CgroupTop, p.CgroupInSlice)
	}
	p = process.ExecParams{}
	sliced.Record().ApplyProcessAttrs(&p)
	if !p.CgroupInSlice {
		t.Error("slice = : InSlice not set")
	}
}

// What counts is where the processes go: with a delegate-subgroup not the
// service's cgroup itself, unless a cgroup namespace has the main process
// born there first.
func TestCgroupLevelsHeldDelegateSubgroup(t *testing.T) {
	const y = "/sys/fs/cgroup/Y/D"
	for name, c := range map[string]struct {
		sub   string
		flags uintptr
		want  map[string]bool
	}{
		"no subgroup": {"", 0, map[string]bool{y: true, y + "/.control": true}},
		"subgroup":    {"main", 0, map[string]bool{y: false, y + "/main": true, y + "/.control": true}},
		"namespace":   {"main", syscall.CLONE_NEWCGROUP, map[string]bool{y: true, y + "/main": true, y + "/.control": true}},
	} {
		set, _ := newTestSet()
		d := NewProcessService(set, "d")
		d.Record().SetCgroupPath(y)
		d.Record().SetDelegate(true, nil)
		d.Record().SetDelegateSubgroup(c.sub)
		d.Record().SetCloneflags(c.flags)
		set.AddService(d)
		b := NewProcessService(set, "b")
		b.Record().SetCgroupPath(y + "/b")
		set.AddService(b)
		var p process.ExecParams
		b.Record().ApplyProcessAttrs(&p)
		for dir, want := range c.want {
			if got := p.CgroupHeld(dir) != ""; got != want {
				t.Errorf("%s: Held(%s) = %v, want %v", name, dir, got, want)
			}
		}
		// The same as where a start puts them.
		var dp process.ExecParams
		d.Record().ApplyProcessAttrs(&dp)
		for _, control := range []bool{false, true} {
			dp.ControlProcess = control
			if sp := dp.SpawnCgroupPath(); p.CgroupHeld(sp) == "" {
				t.Errorf("%s: a process (control %v) starts in %s, which is not held", name, control, sp)
			}
		}
	}
}

// The daemon's shared cgroup is held once a loaded service would run in
// it, or while a process is in it, and not before.
func TestCgroupLevelsSharedHeld(t *testing.T) {
	set, _ := newTestSet()
	shared := t.TempDir()
	set.SetDefaultCgroupPath(shared + "/")
	svc := NewProcessService(set, "svc")
	svc.Record().SetCgroupPath(shared + "/svc")
	set.AddService(svc)
	target := NewInternalService(set, "target") // runs nothing
	set.AddService(target)
	held := func() bool {
		var p process.ExecParams
		svc.Record().ApplyProcessAttrs(&p)
		return p.CgroupHeld(shared) != ""
	}
	if held() {
		t.Error("held, and nothing would run in it")
	}
	procs := filepath.Join(shared, "cgroup.procs")
	if err := os.WriteFile(procs, []byte("42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !held() {
		t.Error("not held, and a process is in it")
	}
	if err := os.WriteFile(procs, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]Service{
		"process": NewProcessService(set, "p"), "bgprocess": NewBGProcessService(set, "b"), "scripted": NewScriptedService(set, "s"),
	} {
		set.AddService(s)
		if !held() {
			t.Errorf("not held, and a %s service would run in it", name)
		}
		set.RemoveService(s)
		if held() {
			t.Errorf("%s: still held once it is unloaded", name)
		}
	}
}

// On the real kernel (pkg/process's delegatedCgroup says how to run it): a
// limited service below the shared cgroup has its limit while no service
// uses that one, and both start, in either order, when one does.
func TestRealCgroupBelowShared(t *testing.T) {
	if os.Getenv("SLINIT_TEST_CGROUP") == "" {
		t.Skip("SLINIT_TEST_CGROUP not set")
	}
	write := func(path, s string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err == nil {
			_, err = f.WriteString(s)
			f.Close()
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	top := "/sys/fs/cgroup" + strings.TrimPrefix(strings.TrimSpace(string(b)), "0::")
	self := filepath.Join(top, "test-self")
	if err := os.Mkdir(self, 0o755); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(self, "cgroup.procs"), strconv.Itoa(os.Getpid()))
	write(filepath.Join(top, "cgroup.subtree_control"), "+memory") // as the root has it on main

	for _, c := range []struct {
		name  string
		order []string
		limit string
	}{
		{"no service uses it", []string{"limited"}, "67108864"},
		{"limited first", []string{"limited", "plain"}, "none"},
		{"limited second", []string{"plain", "limited"}, "none"},
	} {
		t.Run(c.name, func(t *testing.T) {
			shared := filepath.Join(top, "X")
			set, _ := newTestSet()
			set.SetDefaultCgroupPath(shared)
			set.SetCgroupTop(top)
			svcs := map[string]*ProcessService{}
			for _, n := range c.order {
				s := NewProcessService(set, n)
				s.SetCommand([]string{"/bin/sleep", "60"})
				if n == "limited" {
					s.Record().SetCgroupPath(filepath.Join(shared, "svc"))
					s.Record().SetCgroupSettings([]process.CgroupSetting{{File: "memory.max", Value: "67108864"}})
				}
				set.AddService(s)
				svcs[n] = s
			}
			for _, n := range c.order {
				set.StartService(svcs[n])
				if got := waitForState(t, svcs[n], StateStarted, 5*time.Second); got != StateStarted {
					t.Errorf("%s is %v", n, got)
				}
			}
			got := "none"
			if b, err := os.ReadFile(filepath.Join(shared, "svc", "memory.max")); err == nil {
				got = strings.TrimSpace(string(b))
			}
			if got != c.limit {
				t.Errorf("memory.max = %s, want %s", got, c.limit)
			}
			for _, s := range svcs {
				set.StopService(s)
				waitForState(t, s, StateStopped, 5*time.Second)
			}
			if err := process.RemoveCgroupTree(shared); err != nil {
				t.Errorf("cleanup: %v", err)
			}
		})
	}
}
