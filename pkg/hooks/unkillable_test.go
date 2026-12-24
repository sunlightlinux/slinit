package hooks

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// A script stuck in the kernel does not end when it is killed at its time
// limit. The boot waited for its exit all the same, for good.
func TestAScriptNoKillEndsIsLeftBehind(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stuck")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	origWait, origGrace, origHook, origRC := waitAdhoc, killGrace, perScriptTimeout, rcLocalTimeout
	hold := make(chan struct{})
	t.Cleanup(func() {
		close(hold)
		waitAdhoc, killGrace, perScriptTimeout, rcLocalTimeout = origWait, origGrace, origHook, origRC
	})
	wait := waitAdhoc
	waitAdhoc = func(cmd *exec.Cmd) error { <-hold; return wait(cmd) }
	killGrace, perScriptTimeout, rcLocalTimeout = time.Millisecond, 10*time.Millisecond, 10*time.Millisecond
	logger := logging.New(logging.LevelError)
	for name, run := range map[string]func() error{
		"hook":     func() error { return runOne("early", path, logger) },
		"rc.local": func() error { return runRcLocalScript(path, logger) },
	} {
		done := make(chan error, 1)
		go func() { done <- run() }()
		select {
		case err := <-done:
			if !errors.Is(err, process.ErrUnkillable) {
				t.Errorf("%s: %v, want ErrUnkillable", name, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("%s: still waiting past its time limit", name)
		}
	}
}
