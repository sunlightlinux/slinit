package process

import (
	"errors"
	"os/exec"
	"testing"
	"time"
)

func TestWatchExit(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "1000")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	n, err := WatchExit(cmd.Process.Pid)
	if err != nil {
		cmd.Process.Kill()
		t.Skipf("no pidfd: %v", err)
	}
	released, err := WatchExit(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	released.Release()
	select {
	case <-n.Gone():
		t.Fatal("gone while it runs")
	default:
	}
	// A zombie has exited: nobody has waited for it here.
	cmd.Process.Kill()
	select {
	case <-n.Gone():
	case <-time.After(20 * time.Second):
		t.Fatal("the exit was not told")
	}
	n.Release()
	select {
	case <-released.Gone():
		t.Error("a released notice was given")
	default:
	}
	cmd.Wait()
	if _, err := WatchExit(cmd.Process.Pid); !errors.Is(err, ErrNotAlive) {
		t.Errorf("a process that is gone: %v, want ErrNotAlive", err)
	}
}
