package shutdown

import (
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A hook's `kill 0` reaches its own group, not its parent's: run by PID
// 1, the parent's was PID 1's, and SIGTERM there is a reboot.
func TestHookKillZeroSparesTheParent(t *testing.T) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	defer signal.Stop(ch)
	dir := t.TempDir()
	hook, ran := filepath.Join(dir, "hook"), filepath.Join(dir, "ran")
	os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+ran+"\ntrap 'kill 0' EXIT\nexit 0\n"), 0o755)
	useSleepHook(t, hook, 5*time.Second)
	runSleepHook("pre", "mem", nil) // its kill 0 ends the hook itself too
	select {
	case <-ch:
		t.Fatal("the hook's kill 0 reached the process that ran it")
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := os.Stat(ran); err != nil {
		t.Fatal("the hook did not run, so its kill 0 proves nothing")
	}
}

// A tool that outruns its time is killed with everything it started: a
// background child left alive could still write /sys/power/state after
// the sleep was reported failed.
func TestHookTimeoutKillsTheGroup(t *testing.T) {
	dir := t.TempDir()
	hook, marker := filepath.Join(dir, "hook"), filepath.Join(dir, "late")
	os.WriteFile(hook, []byte("#!/bin/sh\n(sleep 1; touch "+marker+") &\nexec sleep 60\n"), 0o755)
	useSleepHook(t, hook, 200*time.Millisecond)
	start := time.Now()
	runSleepHook("pre", "mem", nil)
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("a hook past its time was not killed: returned after %s", d)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Error("the hook's background child outlived the kill and acted")
	}
}

// useSleepHook makes hook the sleep hook, bounded by timeout, for one test.
func useSleepHook(t *testing.T, hook string, timeout time.Duration) {
	t.Helper()
	prevPaths, prevTimeout := sleepHookPaths, sleepHookTimeout
	sleepHookPaths, sleepHookTimeout = []string{hook}, timeout
	t.Cleanup(func() { sleepHookPaths, sleepHookTimeout = prevPaths, prevTimeout })
}
