package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// try-restart leaves a stopped service stopped — what a package hook
// needs — where restart would start it; a started one is restarted.
func TestTryRestart(t *testing.T) {
	set, conn := editTestDaemon(t)
	addEditTestService(set, "web", t.TempDir())
	if err := cmdTryRestart(conn, "web", false, false, false); err != nil {
		t.Fatal(err)
	}
	if st := set.FindService("web", false).State(); st != service.StateStopped {
		t.Fatalf("try-restart of a stopped service left it %v", st)
	}

	set.StartService(set.FindService("web", false))
	deadline := time.Now().Add(2 * time.Second)
	for set.FindService("web", false).State() != service.StateStarted && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	before := set.FindService("web", false).Record().StartedTime()
	time.Sleep(5 * time.Millisecond)
	if err := cmdTryRestart(conn, "web", false, false, false); err != nil {
		t.Fatal(err)
	}
	svc := set.FindService("web", false)
	if st := svc.State(); st != service.StateStarted {
		t.Errorf("try-restart of a started service left it %v", st)
	}
	// Started again, not merely still started.
	if after := svc.Record().StartedTime(); !after.After(before) {
		t.Errorf("not restarted: started at %v before, %v after", before, after)
	}
}

func TestIsEnabled(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("boot", "type = internal\nwaits-for.d = boot.d\n")
	write("foo", "type = internal\n")
	if got := cmdIsEnabled([]string{dir}, "", "foo"); got != 1 {
		t.Errorf("before enable: %d, want 1", got)
	}
	if err := offlineEnable(dir, "", "foo"); err != nil {
		t.Fatal(err)
	}
	if got := cmdIsEnabled([]string{dir}, "", "foo"); got != 0 {
		t.Errorf("after enable: %d, want 0", got)
	}
	if got := cmdIsEnabled([]string{dir}, "", "absent"); got != 4 {
		t.Errorf("no such service: %d, want 4", got)
	}
}

// The service and the one it is enabled from are looked for in every
// directory the daemon loads, in its order: a packaged service in
// /lib/slinit.d enabled from /etc/slinit.d's boot is enabled.
func TestIsEnabledAcrossDirs(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(etc, "boot"), []byte("type = internal\nwaits-for.d = boot.d\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, "chronyd"), []byte("type = internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dirs := []string{etc, lib}
	if got := cmdIsEnabled(dirs, "", "chronyd"); got != 1 {
		t.Errorf("before: %d, want 1 (disabled, not no-such-service)", got)
	}
	if err := os.MkdirAll(filepath.Join(etc, "boot.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../chronyd", filepath.Join(etc, "boot.d", "chronyd")); err != nil {
		t.Fatal(err)
	}
	if got := cmdIsEnabled(dirs, "", "chronyd"); got != 0 {
		t.Errorf("after: %d, want 0", got)
	}
}

func TestStripScriptFlags(t *testing.T) {
	rest, q, nb := stripScriptFlags([]string{"--quiet", "sshd", "--no-block"})
	if len(rest) != 1 || rest[0] != "sshd" || !q || !nb {
		t.Errorf("got %v %v %v", rest, q, nb)
	}
}

// A systemd unit with no native description is enabled as a native
// service is, by the link enable makes from boot; is-enabled answered
// "not found" (4) for it although enable had worked.
func TestIsEnabledSystemdUnit(t *testing.T) {
	native, units := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(native, "boot"), []byte("type = internal\nwaits-for.d = boot.d\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(units, "pw.service"), []byte("[Service]\nExecStart=/bin/true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := isEnabledUnitDirs
	isEnabledUnitDirs = func() []string { return []string{units} }
	t.Cleanup(func() { isEnabledUnitDirs = old })
	dirs := []string{native}
	if got := cmdIsEnabled(dirs, "", "pw"); got != 1 {
		t.Errorf("before enable: %d, want 1", got)
	}
	os.MkdirAll(filepath.Join(native, "boot.d"), 0o755)
	if err := os.Symlink("../pw", filepath.Join(native, "boot.d", "pw")); err != nil {
		t.Fatal(err)
	}
	if got := cmdIsEnabled(dirs, "", "pw"); got != 0 {
		t.Errorf("after enable: %d, want 0", got)
	}
	if got := cmdIsEnabled(dirs, "", "absent"); got != 4 {
		t.Errorf("no such unit: %d, want 4", got)
	}
}

// A systemd unit masked in a higher directory is masked, not the copy
// further down: the loader stops at the mask.
func TestIsEnabledMaskedSystemdUnit(t *testing.T) {
	native, etc, lib := t.TempDir(), t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(native, "boot"), []byte("type = internal\nwaits-for.d = boot.d\n"), 0o644)
	os.WriteFile(filepath.Join(lib, "pw.service"), []byte("[Service]\nExecStart=/bin/true\n"), 0o644)
	if err := os.Symlink("/dev/null", filepath.Join(etc, "pw.service")); err != nil {
		t.Fatal(err)
	}
	old := isEnabledUnitDirs
	isEnabledUnitDirs = func() []string { return []string{etc, lib} }
	t.Cleanup(func() { isEnabledUnitDirs = old })
	if got := cmdIsEnabled([]string{native}, "", "pw"); got != 1 {
		t.Errorf("masked unit: %d, want 1 (masked)", got)
	}
	os.Remove(filepath.Join(etc, "pw.service"))
	os.WriteFile(filepath.Join(etc, "pw.service"), nil, 0o644) // the empty-file mask
	if f, m := findSystemdUnit("pw", []string{etc, lib}); f || !m {
		t.Errorf("empty-file mask: found=%v masked=%v", f, m)
	}
}
