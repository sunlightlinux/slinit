package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// -d names another tree (a chroot's): enable and disable without
// --offline changed the running daemon's links and, with --now or a
// disable, its services.
func TestEnableDisableOtherDirectoryDoesNothing(t *testing.T) {
	const sleeper = "type = process\ncommand = /bin/sleep 1000\n"
	ctl, sd := e2eDaemon(t, map[string]string{
		"boot": "type = internal\nwaits-for.d = waits-for.d\n", "x": sleeper, "y": sleeper,
	})
	if rc, _, stderr := ctl("enable", "--now", "x"); rc != 0 {
		t.Fatalf("enable --now x: exit %d: %s", rc, stderr)
	}
	links := filepath.Join(sd, "waits-for.d")
	other := t.TempDir()
	for _, args := range [][]string{
		{"disable", "x"}, {"disable", "--now", "x"}, {"--dinit-compat", "disable", "x"},
		{"enable", "y"}, {"enable", "--now", "y"},
	} {
		rc, out, errs := ctl(append([]string{"-d", other}, args...)...)
		if rc != 1 || !strings.Contains(errs, "does not load from "+other) {
			t.Errorf("-d other %v: exit %d: %s%s", args, rc, out, errs)
		}
	}
	if _, err := os.Lstat(filepath.Join(links, "x")); err != nil {
		t.Errorf("x's link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(links, "y")); !os.IsNotExist(err) {
		t.Errorf("y's link: %v, want none", err)
	}
	if rc, out, _ := ctl("is-active", "x"); rc != 0 {
		t.Errorf("x: %s (exit %d), want still active", strings.TrimSpace(out), rc)
	}
	if rc, out, _ := ctl("is-active", "y"); rc != 3 {
		t.Errorf("y: %s (exit %d), want inactive", strings.TrimSpace(out), rc)
	}

	// The daemon's own directory is acted on as without -d.
	if rc, _, stderr := ctl("-d", sd, "disable", "--now", "x"); rc != 0 {
		t.Errorf("-d own disable --now x: exit %d: %s", rc, stderr)
	}
}
