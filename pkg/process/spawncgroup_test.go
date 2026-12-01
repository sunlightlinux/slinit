package process

import (
	"syscall"
	"testing"
)

// SpawnCgroupPath is systemd's exec_params_get_cgroup_path: a delegated
// service's main process in its delegate-subgroup, its control processes
// in ".control"; without delegation, the service's cgroup itself.
func TestSpawnCgroupPath(t *testing.T) {
	const cg = "/sys/fs/cgroup/x"
	for _, tc := range []struct {
		name string
		p    ExecParams
		want string
	}{
		{"no cgroup", ExecParams{Delegate: true, DelegateSubgroup: "s"}, ""},
		{"not delegated", ExecParams{CgroupPath: cg, DelegateSubgroup: "s", ControlProcess: true}, cg},
		{"delegated main", ExecParams{CgroupPath: cg, Delegate: true}, cg},
		{"delegated main in its subgroup", ExecParams{CgroupPath: cg, Delegate: true, DelegateSubgroup: "supervisor"}, cg + "/supervisor"},
		{"delegated control", ExecParams{CgroupPath: cg, Delegate: true, ControlProcess: true}, cg + "/.control"},
		{"delegated control with a subgroup", ExecParams{CgroupPath: cg, Delegate: true, DelegateSubgroup: "s", ControlProcess: true}, cg + "/.control"},
	} {
		if got := tc.p.SpawnCgroupPath(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// ValidSubgroupName is systemd's cg_needs_escape inverted.
func TestValidSubgroupName(t *testing.T) {
	for n, want := range map[string]bool{
		"supervisor": true, "payload-1": true, "a.b": true,
		"": false, ".": false, "..": false, "a/b": false, "_x": false, ".control": false,
		"cgroup.procs": false, "memory.max": false, "pids.max": false, "tasks": false,
		"release_agent": false, "notify_on_release": false, "a\x00b": false,
	} {
		if got := ValidSubgroupName(n); got != want {
			t.Errorf("%q: %v, want %v", n, got, want)
		}
	}
}

// With a cgroup namespace the child is born in the service's cgroup,
// the namespace's root, and moved into the subgroup behind the start
// gate; never for a control process's .control alone without one.
func TestMoveAfterFork(t *testing.T) {
	p := ExecParams{CgroupPath: "/sys/fs/cgroup/x", Delegate: true, DelegateSubgroup: "sup", Cloneflags: syscall.CLONE_NEWCGROUP}
	if !moveAfterFork(p) || !hasPostForkAttrs(p) {
		t.Error("namespace + subgroup: not moved after the fork, or no start gate")
	}
	p.Cloneflags = syscall.CLONE_NEWPID
	if moveAfterFork(p) {
		t.Error("no cgroup namespace: moved after the fork")
	}
	p.Cloneflags, p.DelegateSubgroup = syscall.CLONE_NEWCGROUP, ""
	if moveAfterFork(p) {
		t.Error("no subgroup: moved after the fork")
	}
}
