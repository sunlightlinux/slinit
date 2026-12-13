package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A soft reboot syncs in a child process, slinit run again with one
// internal argument, so that a sync that hangs cannot hang the execve
// (pkg/shutdown has the tests of the hang). Here the real thing, as
// PID 1: the child is found and run, it is reaped, and the next
// generation comes up.
func TestSoftRebootSyncsInAChild(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "boot.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho up >>"+dir+"/gen\nexec sleep 100\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeService(t, dir, "boot", "type = process\ncommand = "+script+"\n")
	r := startNS(t, dir, `
mount -t tmpfs none /run || exit 1
exec "$B/slinit" -d "$D/sd" -p "$D/sock" --syslog-socket "" --no-watchdog --log-file "$D/log" --log-level debug -B`)
	sock := filepath.Join(dir, "sock")
	ctl := filepath.Join(nsBinDir(t), "slinitctl")
	generations := func() int {
		b, _ := os.ReadFile(filepath.Join(dir, "gen"))
		return strings.Count(string(b), "up\n")
	}
	waitGen := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); generations() < n; time.Sleep(50 * time.Millisecond) {
			if time.Now().After(deadline) || r.wait(0) {
				log, _ := os.ReadFile(filepath.Join(dir, "log"))
				t.Fatalf("generation %d never started (PID 1: %v)\nstderr:\n%s\nlog:\n%s",
					n, r.cmd.ProcessState, r.stderr.String(), log)
			}
		}
	}
	waitGen(1)
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if exec.Command(ctl, "-p", sock, "is-started", "boot").Run() == nil {
			break
		}
	}
	if out, err := exec.Command(ctl, "-p", sock, "softreboot").CombinedOutput(); err != nil {
		t.Fatalf("slinitctl softreboot: %v\n%s", err, out)
	}
	waitGen(2)
	// The harness ends a namespace by its PID 1's parent-death signal,
	// and that setting does not survive an execve from a thread other
	// than the first, which is what the Go runtime's is: the second
	// generation has to be asked to go.
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if exec.Command(ctl, "-p", sock, "poweroff").Run() == nil {
			break
		}
	}
	if !r.wait(20 * time.Second) {
		t.Errorf("the second generation did not power off")
	}
	b, _ := os.ReadFile(filepath.Join(dir, "log"))
	log := string(b)
	if !strings.Contains(log, "Synced filesystems (child PID ") {
		t.Errorf("the sync did not run in a child\nlog:\n%s", log)
	}
	if strings.Contains(log, "syncing in-process") {
		t.Errorf("fell back to a sync in PID 1 itself\nlog:\n%s", log)
	}
}
