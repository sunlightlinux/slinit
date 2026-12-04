package shutdown

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// Execute keeps SIGHUP, SIGINT and SIGTERM from ending the process that
// runs it. It did so with signal.Ignore, and SIG_IGN survives execve:
// the shutdown hook it starts next, and every system-shutdown script,
// began with those three ignored. A non-interactive shell cannot even
// trap a signal ignored on entry, and a `timeout 10 cmd` in the hook
// could not stop cmd with its SIGTERM - the hook, which Execute waits
// for without a limit, then held the shutdown for good. systemd runs
// its system-shutdown scripts with every signal reset to the default.
func TestExecuteShutdownHookGetsDefaultSignals(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "sigign")
	hook := filepath.Join(dir, "shutdown-hook")
	script := "#!/bin/sh\ngrep SigIgn /proc/$$/status > " + out + "\nexit 0\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	origPaths, origDirs, origWall := shutdownHookPaths, shutdownHookDirs, wallEnabled
	t.Cleanup(func() {
		shutdownHookPaths, shutdownHookDirs, wallEnabled = origPaths, origDirs, origWall
	})
	shutdownHookPaths = []string{hook}
	shutdownHookDirs = nil
	wallEnabled = false

	runExecuteWithMocksHook(t, func() {
		runHookFunc = runShutdownHook
	})

	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("the hook did not run: %v", err)
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		t.Fatalf("unexpected status line %q", b)
	}
	mask, err := strconv.ParseUint(f[1], 16, 64)
	if err != nil {
		t.Fatalf("parse SigIgn %q: %v", f[1], err)
	}
	for _, s := range []syscall.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM} {
		if mask&(1<<(uint(s)-1)) != 0 {
			t.Errorf("shutdown hook started with %v ignored (SigIgn %s)", s, f[1])
		}
	}
}
