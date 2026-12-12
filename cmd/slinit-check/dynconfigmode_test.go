package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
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

// A configuration directory that a UID of the dynamic-user pool owns
// was left by slinit 4.15 to 4.17 and is reported: nothing takes it
// back when its service is no longer dynamic-user, or is never started.
func TestConfigDirsOfPool(t *testing.T) {
	lo, hi := service.DynamicUIDRange()
	owners := map[string]uint32{"/etc/root": 0, "/etc/lo": lo, "/etc/hi": hi, "/etc/below": lo - 1, "/etc/above": hi + 1}
	got := configDirsOfPool([]string{"/etc/root", "/etc/lo", "/etc/missing", "/etc/hi", "/etc/below", "/etc/above"},
		func(p string) (uint32, bool) { u, ok := owners[p]; return u, ok })
	if strings.Join(got, " ") != "/etc/lo /etc/hi" {
		t.Errorf("got %q, want the two a pool UID owns", got)
	}
	if u, ok := dirOwner(t.TempDir()); !ok || int(u) != os.Getuid() {
		t.Errorf("dirOwner of a directory of mine: %d %v", u, ok)
	}
	if _, ok := dirOwner("/proc/self/exe"); ok {
		t.Error("dirOwner took a link for a directory")
	}
}
