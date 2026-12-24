package service

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// A threaded cgroup below the service's refuses the read of cgroup.procs:
// the kill reported an error each round though it had killed everything.
func TestSigkillWithThreadedCgroup(t *testing.T) {
	child := exec.Command("sleep", "60")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	defer child.Process.Kill()
	root := t.TempDir()
	threaded := filepath.Join(root, "threads")
	if err := os.Mkdir(threaded, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cgroup.procs"), []byte(strconv.Itoa(child.Process.Pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func() { readOomdProcs = os.ReadFile }()
	refusal := syscall.EOPNOTSUPP
	readOomdProcs = func(p string) ([]byte, error) {
		if filepath.Dir(p) == threaded {
			return nil, &os.PathError{Op: "read", Path: p, Err: refusal}
		}
		return os.ReadFile(p)
	}
	if n, err := sigkillCgroupProcs(root); n != 1 || err != nil {
		t.Errorf("killed %d, %v; want 1 and no error", n, err)
	}
	if err := child.Wait(); err == nil {
		t.Error("the process was not killed")
	}
	refusal = syscall.EIO
	if _, err := sigkillCgroupProcs(root); err == nil {
		t.Error("another failure is not reported")
	}
	// Nothing above a threaded root is read: that it kills nobody is told.
	refusal = syscall.EOPNOTSUPP
	if n, err := sigkillCgroupProcs(threaded); n != 0 || err == nil {
		t.Errorf("a threaded cgroup of the service: %d killed, error %v", n, err)
	}
}
