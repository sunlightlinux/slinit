package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func whoamiProc(t *testing.T, root string, pid, ppid int, cgroup string) {
	t.Helper()
	d := filepath.Join(root, strconv.Itoa(pid))
	os.MkdirAll(d, 0o755)
	os.WriteFile(filepath.Join(d, "cgroup"), []byte("0::"+cgroup+"\n"), 0o644)
	os.WriteFile(filepath.Join(d, "status"), []byte("Name:\tx\nPPid:\t"+strconv.Itoa(ppid)+"\n"), 0o644)
}

func TestServiceOfPID(t *testing.T) {
	proc := t.TempDir()
	svcs := []svcProcs{
		{name: "web", controlGroup: "/system.slice/web", pid: 100},
		{name: "slice-owner", controlGroup: "/system.slice", pid: 0},
		{name: "plain", pid: 200},
		{name: "sshd", controlGroup: "/system.slice/sshd", pid: 400},
	}
	whoamiProc(t, proc, 400, 1, "/system.slice/sshd")
	whoamiProc(t, proc, 401, 400, "/user.slice/session-1") // moved to its session
	if got, err := serviceOfPID(401, svcs, proc); err == nil {
		t.Errorf("a session shell under sshd: %q, want no service", got)
	}
	whoamiProc(t, proc, 101, 1, "/system.slice/web/worker") // double-forked into web's cgroup
	whoamiProc(t, proc, 102, 1, "/system.slice/webx")        // a sibling, not web's
	whoamiProc(t, proc, 200, 1, "/")
	whoamiProc(t, proc, 201, 200, "/")
	whoamiProc(t, proc, 202, 201, "/")
	whoamiProc(t, proc, 300, 1, "/")
	for pid, want := range map[int]string{101: "web", 102: "slice-owner", 202: "plain", 200: "plain"} {
		if got, err := serviceOfPID(pid, svcs, proc); err != nil || got != want {
			t.Errorf("pid %d: %q %v, want %q", pid, got, err, want)
		}
	}
	if got, err := serviceOfPID(300, svcs, proc); err == nil {
		t.Errorf("pid 300 (no service): got %q", got)
	}
	if _, err := serviceOfPID(999, svcs, proc); err == nil {
		t.Error("a missing process: no error")
	}
}
