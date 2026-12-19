package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// --unregister that could not remove a format said nothing and exited 0.
func TestUnregisterReportsFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the binary")
	}
	root, _, statusDir := setupFakeProcfs(t)
	// Writing to it fails, for root too.
	if err := os.Symlink("/nonexistent/dir/x", filepath.Join(statusDir, "stuck")); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "slinit-binfmt")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("building binary: %v\n%s", err, out)
	}
	out, err := exec.Command(bin, "--root", root, "--unregister").CombinedOutput()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != exitFailure {
		t.Errorf("exit: %v, want status %d", err, exitFailure)
	}
	if !strings.Contains(string(out), "stuck") {
		t.Errorf("the format is not named: %q", out)
	}
}
