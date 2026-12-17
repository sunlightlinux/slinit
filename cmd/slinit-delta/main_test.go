package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// systemdSuffixes are systemd-delta's own, for comparing with it.
var systemdSuffixes = []string{"sysctl.d", "tmpfiles.d", "modules-load.d", "binfmt.d", "systemd/system",
	"systemd/user", "systemd/system-preset", "systemd/user-preset", "udev/rules.d", "modprobe.d"}

func runDelta(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	var so, se bytes.Buffer
	code := run(args, &so, &se, false)
	return so.String(), se.String(), code
}

// On the machine's own /etc, /run and /usr, slinit-delta reports what
// systemd-delta reports, diffs included, over systemd's directories.
// Skipped where systemd-delta is not installed.
func TestSameAsSystemdDelta(t *testing.T) {
	sd, err := exec.LookPath("systemd-delta")
	if err != nil {
		t.Skip("systemd-delta not installed")
	}
	// From 258 on it pairs drop-ins by file name alone, whatever unit they
	// belong to; slinit-delta does what 257 and earlier do.
	out, err := exec.Command(sd, "--version").Output()
	if v := systemdVersion(string(out)); err != nil || v == 0 || v > 257 {
		t.Skipf("systemd-delta of version %d (%v): compared with 257 and earlier", v, err)
	}
	t.Setenv("LANG", "C.UTF-8")
	t.Setenv("LC_ALL", "")
	prev := suffixes
	suffixes = systemdSuffixes
	t.Cleanup(func() { suffixes = prev })
	for _, args := range [][]string{
		nil, {"--diff=no"}, {"-t", "unchanged"}, {"-t", "masked,equivalent,redirected"}, {"-t", "extended"},
		{"--type=overridden", "--diff=no"}, {"sysctl.d"}, {"/usr/lib/udev/rules.d"}, {"/etc"}, {"/usr/lib"},
		{"systemd/system", "--diff=no"}, {"/opt/nothing"}, {"-t", "bogus"},
	} {
		so, se, code := runDelta(t, args...)
		cmd := exec.Command(sd, append([]string{"--no-pager"}, args...)...)
		var wo, we bytes.Buffer
		cmd.Stdout, cmd.Stderr = &wo, &we
		wcode := 0
		if err := cmd.Run(); err != nil {
			wcode = err.(*exec.ExitError).ExitCode()
		}
		if so != wo.String() || code != wcode {
			t.Errorf("%q:\n ours    %d %q\n systemd %d %q", args, code, so, wcode, wo.String())
		}
		if (se == "") != (we.String() == "") {
			t.Errorf("%q: stderr ours %q, systemd %q", args, se, we.String())
		}
	}
}

// systemdVersion is 257 for "systemd 257 (257.13-1)\n+PAM ...", 0 for a
// text that names none.
func systemdVersion(out string) int {
	f := strings.Fields(out)
	if len(f) < 2 || f[0] != "systemd" {
		return 0
	}
	n := 0
	for _, r := range f[1] { // 258~rc1, 257.13
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func TestSystemdVersion(t *testing.T) {
	for out, want := range map[string]int{
		"systemd 257 (257.13-1.el10)\n+PAM\n": 257, "systemd 258~rc1 (258~rc1)\n": 258, "systemd 259.2": 259, "": 0, "other 1": 0,
	} {
		if got := systemdVersion(out); got != want {
			t.Errorf("%q: %d, want %d", out, got, want)
		}
	}
}

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
}

// Every kind of report on a tree of its own, slinit's extensions among
// them.
func TestDeltaKinds(t *testing.T) {
	r := t.TempDir()
	prev := root
	root = r
	t.Cleanup(func() { root = prev })
	t.Setenv("LANG", "C")
	t.Setenv("LC_ALL", "")

	// A merged /usr, as Sunlight's: slinit reads /lib/slinit.d, which is
	// /usr/lib/slinit.d.
	symlink(t, "usr/lib", r+"/lib")
	write(t, r+"/usr/lib/slinit.d/foo", "type = process\ncommand = /bin/a\n")
	write(t, r+"/etc/slinit.d/foo", "type = process\ncommand = /bin/b\n")
	write(t, r+"/usr/lib/slinit.d/bar", "type = internal\n")
	write(t, r+"/etc/slinit.d/bar", "")
	write(t, r+"/usr/lib/slinit.d/baz", "type = internal\n")
	symlink(t, r+"/usr/lib/slinit.d/baz", r+"/etc/slinit.d/baz")
	write(t, r+"/usr/lib/slinit.d/qux", "type = internal\n")
	write(t, r+"/srv/qux", "type = internal\n")
	symlink(t, r+"/srv/qux", r+"/etc/slinit.d/qux")
	write(t, r+"/usr/lib/slinit.d/svc", "type = internal\n")
	write(t, r+"/usr/lib/slinit.d/svc.override", "restart = yes\n")
	write(t, r+"/etc/slinit.conf.d/svc", "restart = yes\n")
	write(t, r+"/usr/lib/slinit.d/only", "type = internal\n")
	write(t, r+"/etc/slinit.d/only.rpmnew", "x\n")
	write(t, r+"/etc/slinit.d/.hidden", "x\n")
	symlink(t, "../only", r+"/etc/slinit.d/boot.d/only")
	write(t, r+"/usr/lib/systemd/system/x.service", "[Service]\n")
	write(t, r+"/etc/systemd/system/x.service.d/a.conf", "[Service]\n")
	// Drop-ins of one name for two units have nothing to do with each other.
	write(t, r+"/usr/lib/systemd/system/u@.service.d/10.conf", "[Unit]\n")
	write(t, r+"/usr/lib/systemd/system/u@0.service.d/10.conf", "")
	write(t, r+"/usr/lib/sysctl.d/10.conf", "a = 1\n")
	write(t, r+"/etc/sysctl.d/10.conf", "a = 2\n")

	so, se, code := runDelta(t, "--diff=no")
	want := `[MASKED]     /etc/slinit.d/bar -> /usr/lib/slinit.d/bar
[EQUIVALENT] /etc/slinit.d/baz -> /usr/lib/slinit.d/baz
[OVERRIDDEN] /etc/slinit.d/foo -> /usr/lib/slinit.d/foo
[REDIRECTED] /etc/slinit.d/qux -> /usr/lib/slinit.d/qux
[EXTENDED]   /usr/lib/slinit.d/svc -> /usr/lib/slinit.d/svc.override
[EXTENDED]   /usr/lib/slinit.d/svc -> /etc/slinit.conf.d/svc
[OVERRIDDEN] /etc/sysctl.d/10.conf -> /usr/lib/sysctl.d/10.conf
[EXTENDED]   /usr/lib/systemd/system/x.service -> /etc/systemd/system/x.service.d/a.conf

8 overridden configuration files found.
`
	if code != 0 || so != want {
		t.Errorf("exit %d, stderr %q, got:\n%s\nwant:\n%s", code, se, so, want)
	}

	// The diff follows an overridden file by default.
	so, _, _ = runDelta(t, "sysctl.d")
	if !strings.Contains(so, "-a = 1\n+a = 2") {
		t.Errorf("no diff:\n%s", so)
	}
	// A path under a prefix limits the report to the files there that
	// are overridden or extended, as systemd-delta's does; then a bad one.
	so, _, code = runDelta(t, "--diff=no", "/usr/lib/slinit.d")
	if code != 0 || !strings.Contains(so, "[EXTENDED]   /usr/lib/slinit.d/svc -> /usr/lib/slinit.d/svc.override") ||
		!strings.Contains(so, "[OVERRIDDEN] /etc/slinit.d/foo -> /usr/lib/slinit.d/foo") ||
		strings.Contains(so, "/etc/slinit.conf.d/svc") || strings.Contains(so, "sysctl") {
		t.Errorf("onlyprefix /usr/lib:\n%s", so)
	}
	if _, se, code = runDelta(t, "/opt/x"); code != 1 || !strings.Contains(se, "Invalid suffix specification /opt/x.") {
		t.Errorf("bad prefix: exit %d %q", code, se)
	}
	so, _, _ = runDelta(t, "-t", "unchanged", "slinit.d")
	if !strings.Contains(so, "[UNCHANGED]  /usr/lib/slinit.d/only") || strings.Contains(so, "rpmnew") ||
		strings.Contains(so, "hidden") || strings.Contains(so, "boot.d") || strings.Contains(so, "svc.override") {
		t.Errorf("unchanged:\n%s", so)
	}
}

// The user instance's own order: /etc, then /usr/lib before
// /usr/local/lib; its conf.d overlays count; a drop-in directory's hidden
// files and directories are no drop-ins.
func TestDeltaSlinitOrderAndDropins(t *testing.T) {
	r := t.TempDir()
	prev := root
	root = r
	t.Cleanup(func() { root = prev })
	t.Setenv("LANG", "C")
	t.Setenv("LC_ALL", "")
	write(t, r+"/usr/lib/slinit.d/user/foo", "type = internal\n")
	write(t, r+"/usr/local/lib/slinit.d/user/foo", "type = process\ncommand = /bin/x\n")
	write(t, r+"/etc/slinit.conf.d/foo", "restart = yes\n")
	write(t, r+"/usr/lib/systemd/system/x.service", "[Service]\n")
	write(t, r+"/etc/systemd/system/x.service.d/.hidden.conf", "[Service]\n")
	if err := os.MkdirAll(r+"/etc/systemd/system/x.service.d/dir.conf", 0o755); err != nil {
		t.Fatal(err)
	}
	so, se, code := runDelta(t, "--diff=no")
	want := `[OVERRIDDEN] /usr/lib/slinit.d/user/foo -> /usr/local/lib/slinit.d/user/foo
[EXTENDED]   /usr/lib/slinit.d/user/foo -> /etc/slinit.conf.d/foo

2 overridden configuration files found.
`
	if code != 0 || so != want {
		t.Errorf("exit %d %q, got:\n%s\nwant:\n%s", code, se, so, want)
	}
}
