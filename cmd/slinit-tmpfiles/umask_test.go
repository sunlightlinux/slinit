package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestMain lets a test run the command itself: with SLINIT_TMPFILES_MAIN
// set, the test binary is slinit-tmpfiles.
func TestMain(m *testing.M) {
	if os.Getenv("SLINIT_TMPFILES_MAIN") == "1" {
		os.Args = append([]string{"slinit-tmpfiles"}, os.Args[1:]...)
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestMissingParentsIgnoreTheUmask: systemd-tmpfiles sets umask 0022
// before it does anything, so the parents it creates are 0755 whoever
// runs it. slinit-tmpfiles kept the caller's umask: run by hand from a
// root shell with umask 077 (a hardened /etc/profile), d /var/lib/a/b
// 0755 svc svc left /var/lib/a at 0700 and the service locked out of
// its own directory.
func TestMissingParentsIgnoreTheUmask(t *testing.T) {
	root := t.TempDir()
	conf := filepath.Join(root, "x.conf")
	leaf := filepath.Join(root, "a", "b", "leaf")
	os.WriteFile(conf, []byte("d "+leaf+" 0755 - -\nf "+filepath.Join(root, "c", "file")+" 0644 - -\n"), 0o644)
	cmd := exec.Command("/bin/sh", "-c", `umask 077 && exec "$0" "$@"`, os.Args[0], conf)
	cmd.Env = append(os.Environ(), "SLINIT_TMPFILES_MAIN=1")
	out, _ := cmd.CombinedOutput() // the chown to root fails when not root
	for _, p := range []string{filepath.Join(root, "a"), filepath.Join(root, "a", "b"), filepath.Join(root, "c")} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if fi.Mode().Perm() != 0o755 {
			t.Errorf("parent %s mode %o, want 0755", p, fi.Mode().Perm())
		}
	}
}
