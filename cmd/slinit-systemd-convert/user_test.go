package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// --user converts for the caller's user instance: %t is the caller's
// $XDG_RUNTIME_DIR and %h the home, both from the environment the
// converter runs in (here a scratch one, never the real one).
func TestConvertUser(t *testing.T) {
	root := t.TempDir()
	units := filepath.Join(root, "systemd", "user")
	os.MkdirAll(units, 0o755)
	unit := filepath.Join(units, "u.service")
	os.WriteFile(unit, []byte("[Service]\nExecStart=/usr/bin/u %t/u.sock %h\n[Install]\nWantedBy=default.target\n"), 0o644)
	home := filepath.Join(root, "home")
	os.MkdirAll(home, 0o755)

	run := func(args ...string) (stdout, stderr string) {
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "SLINIT_CONVERT_RUN_MAIN=1", "HOME="+home, "XDG_RUNTIME_DIR=/run/user/77",
			"XDG_CONFIG_HOME=", "XDG_DATA_HOME=")
		var o, e strings.Builder
		cmd.Stdout, cmd.Stderr = &o, &e
		if err := cmd.Run(); err != nil {
			t.Fatalf("converter %v: %v\n%s", args, err, e.String())
		}
		return o.String(), e.String()
	}
	out, errs := run("--user", "--verbose", unit)
	if !strings.Contains(out, "/usr/bin/u /run/user/77/u.sock "+home) {
		t.Errorf("--user did not expand %%t/%%h for the user:\n%s", out)
	}
	if !strings.Contains(errs, "slinitctl --user enable u") || strings.Contains(errs, "pass --user") {
		t.Errorf("stderr:\n%s", errs)
	}
	// Without --user a unit from a user unit directory is converted for
	// the system instance, as asked, but with a warning.
	out, errs = run(unit)
	if !strings.Contains(out, "/usr/bin/u /run/u.sock /root") || !strings.Contains(errs, "pass --user") {
		t.Errorf("system conversion:\n%s\n%s", out, errs)
	}
}
