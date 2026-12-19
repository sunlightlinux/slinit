package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A start removes what an earlier run left in a delegated cgroup, when it
// is known that nothing runs there, and not what was prepared for the first
// one.
func TestStartRemovesADeadDelegatedCgroup(t *testing.T) {
	old := removeCgroupTreeFunc
	defer func() { removeCgroupTreeFunc = old }()
	for _, kind := range []string{"process", "bgprocess", "scripted"} {
		for _, c := range []struct {
			name, events string
			delegate     bool
			left         bool
			state        ServiceState
			want         int
		}{
			{"dead", "populated 0\nfrozen 0\n", true, true, StateStarting, 1},
			{"prepared before the first start", "populated 0\nfrozen 0\n", true, false, StateStarting, 0},
			{"something lives in it", "populated 1\nfrozen 0\n", true, true, StateStarting, 0},
			{"no cgroup", "", true, true, StateStarting, 0},
			{"no delegate", "populated 0\nfrozen 0\n", false, true, StateStarting, 0},
			{"relaunch", "populated 0\nfrozen 0\n", true, true, StateStarted, 0},
		} {
			set, _ := newTestSet()
			var svc interface {
				Service
				BringUp() bool
			}
			none := []string{"/nonexistent"} // the start fails soon after
			switch kind {
			case "process":
				s := NewProcessService(set, "s")
				s.SetCommand(none)
				svc = s
			case "bgprocess":
				s := NewBGProcessService(set, "s")
				s.SetCommand(none)
				s.SetPIDFile("/nonexistent.pid")
				svc = s
			case "scripted":
				s := NewScriptedService(set, "s")
				s.SetStartCommand(none)
				svc = s
			}
			dir := t.TempDir()
			if c.events != "" {
				if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte(c.events), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			svc.Record().SetCgroupPath(dir)
			svc.Record().SetDelegate(c.delegate, nil)
			set.AddService(svc)
			removed := 0
			removeCgroupTreeFunc = func(p string) error {
				if p == dir {
					removed++
				}
				return nil
			}
			set.queueMu.Lock()
			svc.Record().state.Store(c.state)
			if c.left {
				svc.Record().cgroupLeft = dir
			}
			svc.BringUp()
			got := removed
			svc.Record().state.Store(StateStopped)
			set.queueMu.Unlock()
			if got != c.want {
				t.Errorf("%s, %s: removed %d times, want %d", kind, c.name, got, c.want)
			}
		}
	}
}

// What container managers leave below their cgroup. Every cgroup but a
// leaf hands controllers down.
var leftTrees = map[string][]string{
	"podman, plain containers": {"supervisor", "libpod-payload-aa", "libpod-payload-bb", "libpod-payload-cc/container"},
	"podman, a container running systemd": {"supervisor", "libpod-payload-aa/init.scope",
		"libpod-payload-aa/system.slice/sshd.service", "libpod-payload-aa/user.slice/user-0.slice/session-1.scope",
		"libpod-payload-aa/user.slice/user-0.slice/user@0.service/init.scope"},
	"user manager, desktop": {"init.scope", "session.slice/pipewire.service",
		"app.slice/app-gnome.slice/app-gnome-x.scope", "app.slice/dbus.service"},
	"user manager, rootless podman pod": {"init.scope", "app.slice/podman.service",
		"user.slice/user-libpod_pod_1.slice/libpod-aa.scope/container"},
	"user manager, rootless podman with systemd": {"init.scope", "user.slice/libpod-aa.scope/container/init.scope",
		"user.slice/libpod-aa.scope/container/system.slice/a.service"},
	"kubelet, cgroupfs driver": {"kubepods/burstable/pod1/aa", "kubepods/burstable/pod1/bb",
		"kubepods/besteffort/pod2/cc", "kubepods/pod3/dd"},
	"deeper than controllers are taken out": {"a/b/c/d/e/f/g"},
}

// leftTreeScript makes tree below the current directory, and runs leaf for
// each leaf, whose path is $p.
func leftTreeScript(tree []string, leaf string) string {
	s := "h() { for c in +memory +pids +cpu; do echo $c > $1/cgroup.subtree_control; done 2>/dev/null; }; h .; "
	for _, path := range tree {
		p := "."
		parts := strings.Split(path, "/")
		for i, q := range parts {
			p += "/" + q
			s += "mkdir -p " + p + "; "
			if i < len(parts)-1 {
				s += "h " + p + "; "
			}
		}
		s += "p=" + p + "; " + leaf + " "
	}
	return s
}

// realCgroupTop is a cgroup of the test's own on the real kernel, with the
// test process in a child of it (pkg/process's delegatedCgroup says how to
// run it).
func realCgroupTop(t *testing.T) string {
	t.Helper()
	if os.Getenv("SLINIT_TEST_CGROUP") == "" {
		t.Skip("SLINIT_TEST_CGROUP not set")
	}
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Fatal(err)
	}
	top := "/sys/fs/cgroup" + strings.TrimPrefix(strings.TrimSpace(string(b)), "0::")
	if filepath.Base(top) == "test-self" {
		top = filepath.Dir(top) // an earlier test moved us
	} else {
		self := filepath.Join(top, "test-self")
		if err := os.Mkdir(self, 0o755); err != nil {
			t.Skipf("the cgroup is not delegated: %v", err)
		}
		if err := os.WriteFile(filepath.Join(self, "cgroup.procs"), []byte("0"), 0); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{"+memory", "+pids", "+cpu"} {
		if err := os.WriteFile(filepath.Join(top, "cgroup.subtree_control"), []byte(c), 0); err != nil {
			t.Skipf("the cgroup is not delegated: %v", err)
		}
	}
	return top
}

// cleanCgroup empties and removes the service's cgroup.
func cleanCgroup(t *testing.T, set *ServiceSet, svc Service, cg string) {
	t.Helper()
	set.ForceStopService(svc)
	waitForState(t, svc, StateStopped, 5*time.Second)
	_ = process.KillCgroup(cg, 9)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		err := process.RemoveCgroupTree(cg)
		if err == nil {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("cleanup: %v", err)
		}
	}
}

// A start over a dead tree goes through: with delegate for any that a stop
// had to leave, and for what container managers leave in any case.
func TestRealStartOverADeadTree(t *testing.T) {
	top := realCgroupTop(t)
	cg := filepath.Join(top, "svc")
	for name, tree := range leftTrees {
		for _, delegate := range []bool{true, false} {
			if err := os.MkdirAll(cg, 0o755); err != nil {
				t.Fatal(err)
			}
			sh := exec.Command("/bin/sh", "-c", leftTreeScript(tree, ""))
			sh.Dir = cg
			if out, err := sh.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			set, _ := newTestSet()
			svc := NewProcessService(set, "s")
			svc.SetCommand([]string{"/bin/sleep", "60"})
			svc.Record().SetCgroupPath(cg)
			svc.Record().SetDelegate(delegate, nil)
			if delegate && strings.HasPrefix(name, "deeper") {
				svc.Record().cgroupLeft = cg
			}
			set.AddService(svc)
			set.StartService(svc)
			want := StateStarted
			if !delegate && strings.HasPrefix(name, "deeper") {
				want = StateStopped
			}
			if got := waitForState(t, svc, want, 5*time.Second); got != want {
				t.Errorf("%s, delegate %v: %v, want %v", name, delegate, got, want)
			}
			cleanCgroup(t, set, svc, cg)
		}
	}
}

// Processes in the containers outlive the main process, so the stop leaves
// the tree. A start while they live ends none of them; the one after they
// ended goes through.
func TestRealStartAfterOrphans(t *testing.T) {
	top := realCgroupTop(t)
	cg := filepath.Join(top, "svc")
	for name, tree := range leftTrees {
		if err := os.MkdirAll(cg, 0o755); err != nil {
			t.Fatal(err)
		}
		set, _ := newTestSet()
		svc := NewProcessService(set, "s")
		svc.Record().SetCgroupPath(cg)
		svc.Record().SetDelegate(true, nil)
		again := filepath.Join(t.TempDir(), "again")
		svc.SetCommand([]string{"/bin/sh", "-c", "[ -e " + again + " ] && exec sleep 60; cd " + cg +
			"; mkdir boot; echo $$ > boot/cgroup.procs; " +
			leftTreeScript(tree, "setsid sleep 60 </dev/null >/dev/null 2>&1 & echo $! > $p/cgroup.procs;") +
			"sleep 0.2; : > " + again + "; exit 3"})
		set.AddService(svc)
		leaf := filepath.Join(cg, tree[len(tree)-1])

		set.StartService(svc)
		for end := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			if _, err := os.Stat(again); err == nil && svc.State() == StateStopped {
				break
			}
			if time.Now().After(end) {
				t.Fatalf("%s: the main process has not ended: %v", name, svc.State())
			}
		}
		if populated, err := readCgroupPopulated(leaf); err != nil || !populated {
			t.Fatalf("%s: no process outlived the main one: %v", name, err)
		}
		set.StartService(svc)
		time.Sleep(100 * time.Millisecond)
		if populated, err := readCgroupPopulated(leaf); err != nil || !populated {
			t.Errorf("%s: a start ended what runs in the cgroup: %v", name, err)
		}

		_ = process.KillCgroup(cg, 9)
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if populated, _ := cgroupProcesses(cg); !populated && svc.State() == StateStopped {
				break
			}
		}
		set.StartService(svc)
		if got := waitForState(t, svc, StateStarted, 5*time.Second); got != StateStarted {
			t.Errorf("%s: the start after they ended: %v", name, got)
		}
		if _, err := os.Stat(leaf); !os.IsNotExist(err) {
			t.Errorf("%s: the old tree is still there: %v", name, err)
		}
		cleanCgroup(t, set, svc, cg)
	}
}
