package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// slinit-check says, once, that a dynamic-user service cannot read a
// configuration directory created with a mode that lacks o+rx.
func TestDynamicUserConfigDirectoryModeIsWarnedAbout(t *testing.T) {
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go toolchain")
	}
	bin := filepath.Join(t.TempDir(), "slinit-check")
	if out, err := exec.Command(gobin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	for mode, want := range map[string]int{"0750": 1, "0755": 0} {
		dir := t.TempDir()
		body := "type = process\ncommand = /bin/true\ndynamic-user = yes\n" +
			"configuration-directory = x\nconfiguration-directory-mode = " + mode + "\n"
		if err := os.WriteFile(filepath.Join(dir, "svc"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command(bin, "-d", dir, "svc").CombinedOutput()
		if err != nil {
			t.Fatalf("slinit-check failed: %v\n%s", err, out)
		}
		if n := strings.Count(string(out), "WARNING [svc]: configuration-directory-mode"); n != want {
			t.Errorf("mode %s: %d warning(s), want %d:\n%s", mode, n, want, out)
		}
	}
}
