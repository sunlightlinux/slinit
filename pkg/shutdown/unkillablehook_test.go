package shutdown

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A hook stuck in the kernel does not end when it is killed at its time
// limit. The suspend waited for its exit all the same, for good.
func TestAHookNoKillEndsIsLeftBehind(t *testing.T) {
	hook := filepath.Join(t.TempDir(), "sleep-hook")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	origRun, origGrace, origTimeout, origPaths := runAdhoc, killGrace, sleepHookTimeout, sleepHookPaths
	hold := make(chan struct{})
	t.Cleanup(func() {
		close(hold)
		runAdhoc, killGrace, sleepHookTimeout, sleepHookPaths = origRun, origGrace, origTimeout, origPaths
	})
	runAdhoc = func(*exec.Cmd) error { <-hold; return nil }
	killGrace, sleepHookTimeout, sleepHookPaths = time.Millisecond, 10*time.Millisecond, []string{hook}
	done := make(chan error, 1)
	go func() {
		runSleepHook("pre", "mem", testLogger())
		_, err := runSleepHookScript(hook, "pre", "suspend", "mem")
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, process.ErrUnkillable) {
			t.Errorf("%v; want ErrUnkillable", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still waiting for the hook past its time limit")
	}
}
