package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
)

func TestMaskUnmask(t *testing.T) {
	dir := t.TempDir()
	if err := cmdMask(dir, "foo"); err != nil {
		t.Fatal(err)
	}
	if got := cmdIsEnabled([]string{dir}, "", "foo"); got != 1 {
		t.Errorf("is-enabled of a masked service: %d, want 1 (masked)", got)
	}
	if err := cmdMask(dir, "foo"); err != nil {
		t.Errorf("masking twice: %v", err)
	}
	if err := cmdUnmask(dir, "foo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(dir, "foo")); !os.IsNotExist(err) {
		t.Errorf("unmask left %v", err)
	}
	// A real description is neither masked over nor removed by unmask.
	real := filepath.Join(dir, "bar")
	os.WriteFile(real, []byte("type = internal\n"), 0o644)
	if err := cmdMask(dir, "bar"); err == nil {
		t.Error("masked over a real description")
	}
	if err := cmdUnmask(dir, "bar"); err != nil {
		t.Errorf("unmask of an unmasked service: %v", err)
	}
	if _, err := os.Stat(real); err != nil {
		t.Errorf("unmask touched a real description: %v", err)
	}
	for _, bad := range []string{"../x", "a/b", ""} {
		if err := cmdMask(dir, bad); err == nil {
			t.Errorf("mask %q accepted", bad)
		}
	}
}

func TestListUnitFiles(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(etc, "boot"), []byte("type = internal\nwaits-for.d = boot.d\n"), 0o644)
	os.MkdirAll(filepath.Join(etc, "boot.d"), 0o755)
	os.WriteFile(filepath.Join(etc, "on"), []byte("type = internal\n"), 0o644)
	os.Symlink("../on", filepath.Join(etc, "boot.d", "on"))
	os.WriteFile(filepath.Join(lib, "off"), []byte("type = internal\n"), 0o644)
	os.WriteFile(filepath.Join(lib, "hidden"), []byte("type = internal\n"), 0o644)
	os.Symlink(os.DevNull, filepath.Join(etc, "hidden"))
	os.WriteFile(filepath.Join(etc, "on.override"), []byte("x"), 0o644)
	old := maskSearchDirs
	maskSearchDirs = []string{etc, lib}
	t.Cleanup(func() { maskSearchDirs = old })
	var b strings.Builder
	cmdListUnitFiles(&b, maskSearchDirs, listFilter{legend: true})
	out := b.String()
	state := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			state[f[0]] = f[1]
		}
	}
	for n, want := range map[string]string{"on": "enabled", "off": "disabled", "hidden": "masked", "boot": "disabled"} {
		if state[n] != want {
			t.Errorf("%s: %q, want %q:\n%s", n, state[n], want, out)
		}
	}
	if !strings.Contains(out, "4 service files listed.") {
		t.Errorf("count:\n%s", out)
	}
	if strings.Contains(out, "override") || strings.Contains(out, "boot.d") {
		t.Errorf("a non-description listed:\n%s", out)
	}
}

// Where a real description x1.service exists, x1 and x1.service are two
// services, and the mask of one is not the other's: is-enabled x1 said
// masked, and unmask x1 removed the mask of x1.service.
func TestMaskOfADistinctSuffixService(t *testing.T) {
	etc, lib := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(etc, "boot"), []byte("type = internal\nwaits-for.d = boot.d\n"), 0o644)
	for _, n := range []string{"x1", "x1.service", "x2", "x2.service"} {
		os.WriteFile(filepath.Join(lib, n), []byte("type = internal\n"), 0o644)
	}
	theirs := filepath.Join(etc, "x1.service")
	if err := os.Symlink(os.DevNull, theirs); err != nil {
		t.Fatal(err)
	}
	old := maskSearchDirs
	maskSearchDirs = []string{etc, lib}
	t.Cleanup(func() { maskSearchDirs = old })

	if word, rc, err := isEnabledVerdict(maskSearchDirs, "", "x1"); word != "disabled" || rc != 1 {
		t.Errorf("is-enabled x1: %q, %d (%v), want disabled, 1", word, rc, err)
	}
	if word, rc, _ := isEnabledVerdict(maskSearchDirs, "", "x1.service"); word != "masked" || rc != 1 {
		t.Errorf("is-enabled x1.service: %q, %d, want masked, 1", word, rc)
	}
	if p := maskedIn("x1"); p != "" {
		t.Errorf("maskedIn(x1) = %s, the mask of another service", p)
	}
	if p := maskedIn("x1.service"); p != theirs {
		t.Errorf("maskedIn(x1.service) = %q, want %s", p, theirs)
	}
	if err := cmdUnmask(etc, "x1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(theirs); err != nil {
		t.Errorf("unmask x1 removed the mask of x1.service: %v", err)
	}
	// And x1 can be masked beside it, under its own name.
	if err := cmdMask(etc, "x1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(etc, "x1")); err != nil {
		t.Errorf("mask x1 made no link x1 (taken for masked already?): %v", err)
	}
	if err := cmdUnmask(etc, "x1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(theirs); err != nil {
		t.Errorf("unmask x1 removed the mask of x1.service: %v", err)
	}
	if err := cmdUnmask(etc, "x1.service"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(theirs); err == nil {
		t.Error("unmask x1.service left its mask")
	}
	// No such second service: the link NAME.service is NAME's mask.
	os.WriteFile(filepath.Join(lib, "x3"), []byte("type = internal\n"), 0o644)
	os.Symlink(os.DevNull, filepath.Join(etc, "x3.service"))
	if word, _, _ := isEnabledVerdict(maskSearchDirs, "", "x3"); word != "masked" {
		t.Errorf("is-enabled x3, masked as x3.service: %q", word)
	}
}

// Where a real description ex.service exists, the enable link
// boot.d/ex.service is that service's: is-enabled ex said enabled,
// offline enable ex made no link, and offline disable ex removed the
// other service's.
func TestEnableLinkOfADistinctSuffixService(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "boot"), []byte("type = internal\nwaits-for.d = boot.d\n"), 0o644)
	os.MkdirAll(filepath.Join(dir, "boot.d"), 0o755)
	for _, n := range []string{"ex", "ex.service", "ey"} {
		os.WriteFile(filepath.Join(dir, n), []byte("type = internal\n"), 0o644)
	}
	theirs := filepath.Join(dir, "boot.d", "ex.service")
	own := filepath.Join(dir, "boot.d", "ex")
	os.Symlink("../ex.service", theirs)
	exists := func(p string) bool { _, err := os.Lstat(p); return err == nil }
	dirs := []string{dir}

	if word, rc, err := isEnabledVerdict(dirs, "", "ex"); word != "disabled" || rc != 1 {
		t.Errorf("is-enabled ex: %q, %d (%v), want disabled, 1", word, rc, err)
	}
	if word, rc, err := isEnabledVerdict(dirs, "", "ex.service"); word != "enabled" || rc != 0 {
		t.Errorf("is-enabled ex.service: %q, %d (%v), want enabled, 0", word, rc, err)
	}
	if err := offlineEnable(dir, "", "ex"); err != nil {
		t.Fatal(err)
	}
	if !exists(own) {
		t.Error("enable ex made no link boot.d/ex")
	}
	if err := offlineDisable(dir, "", "ex"); err != nil {
		t.Fatal(err)
	}
	if exists(own) || !exists(theirs) {
		t.Errorf("disable ex: link ex left %v, link ex.service (another service's) kept %v", exists(own), exists(theirs))
	}
	if err := offlineDisable(dir, "", "ex"); err != nil {
		t.Fatal(err)
	}
	if !exists(theirs) {
		t.Error("a second disable ex removed the link of ex.service")
	}
	if err := offlineDisable(dir, "", "ex.service"); err != nil || exists(theirs) {
		t.Errorf("disable ex.service: %v, link left %v", err, exists(theirs))
	}

	// No such second service: the link ey.service enables ey, and
	// disable ey removes it.
	old := filepath.Join(dir, "boot.d", "ey.service")
	os.Symlink("../ey.service", old)
	if word, rc, _ := isEnabledVerdict(dirs, "", "ey"); word != "enabled" || rc != 0 {
		t.Errorf("is-enabled ey, enabled by the link ey.service: %q, %d", word, rc)
	}
	if err := offlineEnable(dir, "", "ey"); err != nil || exists(filepath.Join(dir, "boot.d", "ey")) {
		t.Errorf("enable ey, enabled as ey.service: %v, a second link made %v", err, exists(filepath.Join(dir, "boot.d", "ey")))
	}
	if err := offlineDisable(dir, "", "ey"); err != nil || exists(old) {
		t.Errorf("disable ey: %v, link ey.service left %v", err, exists(old))
	}
}

// Without a daemon mask --now has nothing to stop: it exited 1 after
// masking. A daemon the user named that is not there stays an error.
func TestMaskNowWithoutDaemon(t *testing.T) {
	conf := t.TempDir()
	run := func(args ...string) (int, string, string) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestMainHelper$")
		cmd.Env = []string{"SLINITCTL_TEST_ARGS=" + strings.Join(args, "\x1f"),
			"HOME=" + conf, "XDG_CONFIG_HOME=" + conf, "XDG_RUNTIME_DIR=" + conf}
		var o, e strings.Builder
		cmd.Stdout, cmd.Stderr = &o, &e
		if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), o.String(), e.String()
	}
	rc, out, errs := run("--user", "mask", "--now", "a")
	if rc != 0 || !strings.Contains(out, "Nothing stopped") {
		t.Errorf("mask --now without a daemon: exit %d: %s%s", rc, out, errs)
	}
	if !config.IsMaskFile(filepath.Join(conf, "slinit.d", "a")) {
		t.Error("a is not masked")
	}
	rc, out, errs = run("--user", "-p", filepath.Join(conf, "gone"), "mask", "--now", "b")
	if rc != 1 || !strings.Contains(errs, "not stopped") {
		t.Errorf("mask --now with a named socket that is not there: exit %d: %s%s", rc, out, errs)
	}
}

// -d names another tree (a chroot's): mask --now masked there and then
// stopped the running system's service of that name.
func TestMaskNowOtherDirectoryStopsNothing(t *testing.T) {
	ctl, _ := e2eDaemon(t, map[string]string{
		"boot": "type = internal\n", "x": "type = process\ncommand = /bin/sleep 1000\n",
	})
	if rc, _, stderr := ctl("start", "x"); rc != 0 {
		t.Fatalf("start x: exit %d: %s", rc, stderr)
	}
	other := t.TempDir()
	rc, out, errs := ctl("-d", other, "mask", "--now", "x")
	if rc != 0 || !strings.Contains(out, "Nothing stopped") {
		t.Errorf("mask --now in another directory: exit %d: %s%s", rc, out, errs)
	}
	if rc, out, _ := ctl("is-active", "x"); rc != 0 {
		t.Errorf("x after mask --now elsewhere: %s (exit %d), want still active", strings.TrimSpace(out), rc)
	}
	if !config.IsMaskFile(filepath.Join(other, "x")) {
		t.Error("x is not masked in the other directory")
	}
}

// mask --now stops what runs, as systemctl mask --now; it was refused, so
// a package's removal hook masked nothing. A service that is not loaded
// is masked all the same.
func TestMaskNowStopsE2E(t *testing.T) {
	const sleeper = "type = process\ncommand = /bin/sleep 1000\n"
	ctl0, sd := e2eDaemon(t, map[string]string{
		"boot": "type = internal\n", "idle": sleeper,
	})
	ctl := func(args ...string) (int, string, string) { return ctl0(append([]string{"-d", sd}, args...)...) }
	// Loaded and running, and its description gone from the directory
	// the mask goes in, as with a package being removed.
	if rc, _, stderr := ctl("start", "idle"); rc != 0 {
		t.Fatalf("start idle: exit %d: %s", rc, stderr)
	}
	if err := os.Remove(filepath.Join(sd, "idle")); err != nil {
		t.Fatal(err)
	}
	if rc, _, stderr := ctl("mask", "--now", "idle"); rc != 0 {
		t.Fatalf("mask --now idle: exit %d: %s", rc, stderr)
	}
	if rc, out, _ := ctl("is-active", "idle"); rc != 3 {
		t.Errorf("idle after mask --now: %s (exit %d), want inactive", strings.TrimSpace(out), rc)
	}
	if rc, _, stderr := ctl("mask", "--now", "ghost"); rc != 0 {
		t.Fatalf("mask --now ghost: exit %d: %s", rc, stderr)
	}
	if rc, out, _ := ctl("is-enabled", "ghost"); rc != 1 || strings.TrimSpace(out) != "masked" {
		t.Errorf("is-enabled ghost: %q (exit %d), want masked", out, rc)
	}
	if rc, _, _ := ctl("unmask", "--now", "ghost"); rc == 0 {
		t.Error("unmask --now: exit 0, want a refusal")
	}
	if rc, _, _ := ctl("-o", "mask", "--now", "other"); rc != 2 {
		t.Errorf("offline mask --now: exit %d, want 2", rc)
	}
}
