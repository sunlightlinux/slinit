package process

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

// ownCgroupAt makes a hierarchy with the cgroups named, and this process in
// the one that own ("/a/b") says.
func ownCgroupAt(t *testing.T, own string, cgroups ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, c := range cgroups {
		if err := os.MkdirAll(filepath.Join(root, c), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, c, "cgroup.procs"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "cgroup")
	if err := os.WriteFile(file, []byte("4:memory:/x\n0::"+own+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldFile, oldRoot := procSelfCgroup, cgroupRoot
	procSelfCgroup, cgroupRoot = file, root
	t.Cleanup(func() { procSelfCgroup, cgroupRoot = oldFile, oldRoot })
	return root
}

func TestCgroupHoldsSelf(t *testing.T) {
	check := func(root string, want map[string]bool) {
		t.Helper()
		for p, held := range want {
			if p != "" {
				p = root + p
			}
			if got := CgroupHoldsSelf(p); got != held {
				t.Errorf("%s: %v, want %v", p, got, held)
			}
		}
	}
	root := ownCgroupAt(t, "/m/init.scope", ".", "m", "m/init.scope", "m/init.scope/x", "m/web", "unified")
	if err := os.Symlink(root, filepath.Join(root, "again")); err != nil {
		t.Fatal(err)
	}
	check(root, map[string]bool{
		"": false, "/": true, "/m": true, "/m/": true, "/m/init.scope": true, "/m/web/../init.scope": true,
		"/again": true, "/again/m/init.scope": true, "/again/m/web": false,
		"/m/web": false, "/m/init.scope/x": false, "/m/init": false, "/gone": false, "/unified": false,
	})
	// v2 beside the v1 controllers.
	root = ownCgroupAt(t, "/init.scope", "unified", "unified/init.scope", "unified/web", "memory")
	check(root, map[string]bool{"/unified": true, "/unified/init.scope": true, "/unified/web": false, "/memory": false})
}

// fakeKill has the signals of KillCgroup recorded in place of sent.
func fakeKill(t *testing.T) *[]string {
	t.Helper()
	var sent []string
	old := killPID
	killPID = func(pid int, sig syscall.Signal) error {
		sent = append(sent, fmt.Sprintf("%d %d", pid, sig))
		return nil
	}
	t.Cleanup(func() { killPID = old })
	return &sent
}

// Whatever the cgroup it is given, KillCgroup spares the process that calls
// it: for PID 1 the signal is a reboot. cgroup.kill spares nobody. No signal
// is sent here: the kill is a fake, and the other pid one no kernel gives.
func TestKillCgroupSparesSelf(t *testing.T) {
	root := ownCgroupAt(t, "/m/init.scope", ".", "m", "m/init.scope")
	const other = 1 << 30
	procs := fmt.Sprintf("%d\n%d\n", os.Getpid(), other)
	if err := os.WriteFile(root+"/m/init.scope/cgroup.procs", []byte(procs), 0o644); err != nil {
		t.Fatal(err)
	}
	kill := root + "/m/cgroup.kill"
	if err := os.WriteFile(kill, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	sent := fakeKill(t)
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		*sent = nil
		if err := KillCgroup(root+"/m", sig); err != nil {
			t.Fatal(err)
		}
		if want := fmt.Sprintf("%d %d", other, sig); !slices.Equal(*sent, []string{want}) {
			t.Errorf("sent %q, want %q alone", *sent, want)
		}
	}
	if b, err := os.ReadFile(kill); err != nil || len(b) != 0 {
		t.Errorf("cgroup.kill: %q, %v; want it left alone, with the caller in the cgroup", b, err)
	}
}

// With no descriptor free the cgroup slinit is in is still known, and where
// it cannot be read at all no whole cgroup is killed: its processes are, one
// by one, without slinit.
func TestOwnCgroupUnreadable(t *testing.T) {
	setup := func(t *testing.T) (dir, kill string) {
		fakeKill(t)
		dir = ownCgroupAt(t, "/init.scope", ".", "init.scope") + "/init.scope"
		kill = filepath.Join(dir, "cgroup.kill")
		if err := os.WriteFile(kill, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		return dir, kill
	}
	untouched := func(t *testing.T, kill string) {
		t.Helper()
		if b, err := os.ReadFile(kill); err != nil || len(b) != 0 {
			t.Errorf("cgroup.kill: %q, %v; want it left alone", b, err)
		}
	}
	for _, reserve := range []bool{true, false} {
		t.Run(fmt.Sprintf("no descriptor, reserve %v", reserve), func(t *testing.T) {
			dir, kill := setup(t)
			if reserve {
				holdReserve(t)
			}
			t.Run("", func(t *testing.T) {
				fillDescriptorTable(t)
				if !CgroupMayHoldSelf(dir) {
					t.Error("the own cgroup may be killed whole")
				}
				if CgroupHoldsSelf(dir) != reserve {
					t.Errorf("held %v, want %v", !reserve, reserve)
				}
				if err := KillCgroup(dir, syscall.SIGKILL); reserve && err != nil {
					t.Errorf("KillCgroup: %v", err)
				}
			})
			untouched(t, kill)
		})
	}
	t.Run("no /proc", func(t *testing.T) {
		dir, kill := setup(t)
		procSelfCgroup = dir + "/none"
		if CgroupHoldsSelf(dir) || !CgroupMayHoldSelf(dir) {
			t.Error("a load is refused, or a kill is not")
		}
		if err := KillCgroup(dir, syscall.SIGKILL); err != nil {
			t.Error(err)
		}
		untouched(t, kill)
	})
}
