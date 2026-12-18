package process

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

// startKillTarget starts a process of its own to signal.
func startKillTarget(t *testing.T) *exec.Cmd {
	t.Helper()
	c := exec.Command("sleep", "300")
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Process.Kill(); _ = c.Wait() })
	return c
}

func stubCgroupProcs(t *testing.T, f func(string) ([]byte, error)) {
	t.Helper()
	old := readCgroupProcs
	readCgroupProcs = f
	t.Cleanup(func() { readCgroupProcs = old })
}

// A process forked after cgroup.procs was read gets the signal too.
func TestSignalReachesAProcessForkedMeanwhile(t *testing.T) {
	first, late := startKillTarget(t), startKillTarget(t)
	looks := 0
	stubCgroupProcs(t, func(string) ([]byte, error) {
		looks++
		list := strconv.Itoa(first.Process.Pid) + "\n"
		if looks > 1 {
			list += strconv.Itoa(late.Process.Pid) + "\n"
		}
		return []byte(list), nil
	})
	if err := killPIDsFromCgroupProcs("/x", syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if looks < 2 {
		t.Fatalf("looked %d times: the process forked meanwhile got no signal", looks)
	}
	_ = late.Wait()
	ws, ok := late.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || ws.Signal() != syscall.SIGTERM {
		t.Errorf("the late process ended with %v, want SIGTERM", late.ProcessState)
	}
}

// What forks without end does not hold the walk for good.
func TestSignalRoundsAreBounded(t *testing.T) {
	looks := 0
	stubCgroupProcs(t, func(string) ([]byte, error) {
		looks++
		if looks > 100 {
			t.Fatal("the walk does not end")
		}
		// Above any pid_max: ESRCH, nothing on the host is signalled.
		return []byte(strconv.Itoa(1<<30+looks) + "\n"), nil
	})
	if err := killPIDsFromCgroupProcs("/x", syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if looks != maxKillRounds {
		t.Errorf("looked %d times, want %d", looks, maxKillRounds)
	}
}

// cgroup.procs of a threaded cgroup cannot be read (EOPNOTSUPP); its
// processes are in the list of the domain above, so it is no error there,
// and still one for the cgroup the walk began at.
func TestThreadedChildCgroupIsNoError(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "thr"), 0o755); err != nil {
		t.Fatal(err)
	}
	threaded := filepath.Join(root, "thr")
	stubCgroupProcs(t, func(p string) ([]byte, error) {
		if p == threaded {
			return nil, &os.PathError{Op: "read", Path: p, Err: syscall.EOPNOTSUPP}
		}
		return nil, nil
	})
	left := 16
	if err := killCgroupRecursive(root, syscall.SIGTERM, &left); err != nil {
		t.Errorf("a threaded child: %v", err)
	}
	left = 16
	if err := killCgroupRecursive(threaded, syscall.SIGTERM, &left); !errors.Is(err, syscall.EOPNOTSUPP) {
		t.Errorf("a threaded root: %v, want EOPNOTSUPP", err)
	}
}
