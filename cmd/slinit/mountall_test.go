package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// Rescue mode runs `mount -a` with a timeout so that a mount hanging on
// an unreachable NFS server cannot keep the operator from the shell.
// mount forks a helper (mount.nfs) that holds the output pipe; killing
// mount at the timeout left CombinedOutput waiting for that pipe, and
// the rescue shell never came up.
func TestMountLocalFsBestEffortTimeoutWithLingeringHelper(t *testing.T) {
	dir := t.TempDir()
	fake := filepath.Join(dir, "mount")
	// The helper outlives the killed mount and keeps stdout open.
	script := "#!/bin/sh\nsleep 20 &\nexec sleep 20\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	origC, origT := mountCandidates, mountAllTimeout
	mountCandidates, mountAllTimeout = []string{fake}, 200*time.Millisecond
	defer func() { mountCandidates, mountAllTimeout = origC, origT }()

	done := make(chan struct{})
	go func() {
		mountLocalFsBestEffort(logging.New(logging.LevelError))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		t.Fatal("mountLocalFsBestEffort did not return after its timeout: the rescue shell would never start")
	}
}

// A mount in an uninterruptible wait for a disk does not end when it is
// killed, and the shell never came up either.
func TestMountLocalFsBestEffortNoKillEndsIt(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "mount")
	if err := os.WriteFile(fake, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	origC, origT, origG, origO := mountCandidates, mountAllTimeout, mountAllGrace, mountAllOutput
	hold := make(chan struct{})
	defer func() {
		close(hold)
		mountCandidates, mountAllTimeout, mountAllGrace, mountAllOutput = origC, origT, origG, origO
	}()
	mountCandidates, mountAllTimeout, mountAllGrace = []string{fake}, 10*time.Millisecond, time.Millisecond
	mountAllOutput = func(*exec.Cmd) ([]byte, error) { <-hold; return nil, nil }

	done := make(chan struct{})
	go func() {
		mountLocalFsBestEffort(logging.New(logging.LevelError))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("still waiting for mount past its time limit: the rescue shell would never start")
	}
}
