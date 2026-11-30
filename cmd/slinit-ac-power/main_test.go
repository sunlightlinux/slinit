package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func write(t *testing.T, p, v string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(v+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestACPowerCLI(t *testing.T) {
	r := t.TempDir()
	prev := sysRoot
	sysRoot = r
	t.Cleanup(func() { sysRoot = prev })
	b := r + "/sys/class/power_supply/BAT0"
	write(t, b+"/type", "Battery")
	write(t, b+"/present", "1")
	write(t, b+"/status", "Discharging")
	write(t, b+"/capacity", "4")
	for _, tc := range []struct {
		args []string
		out  string
		code int
	}{
		{nil, "", 1},
		{[]string{"-v"}, "no\n", 1},
		{[]string{"--low", "--verbose"}, "yes\n", 0},
		{[]string{"x"}, "", 1},
	} {
		var so, se bytes.Buffer
		if code := run(tc.args, &so, &se); code != tc.code || so.String() != tc.out {
			t.Errorf("%q: exit %d %q (%q), want %d %q", tc.args, code, so.String(), se.String(), tc.code, tc.out)
		}
	}
	write(t, r+"/sys/class/power_supply/AC/type", "Mains")
	write(t, r+"/sys/class/power_supply/AC/online", "1")
	var so, se bytes.Buffer
	if code := run([]string{"-v"}, &so, &se); code != 0 || so.String() != "yes\n" {
		t.Errorf("on AC: exit %d %q", code, so.String())
	}
}

// On this machine slinit-ac-power answers as systemd-ac-power, where it
// is installed.
func TestSameAsSystemdACPower(t *testing.T) {
	sd, err := exec.LookPath("systemd-ac-power")
	if err != nil {
		t.Skip("systemd-ac-power not installed")
	}
	for _, args := range [][]string{{"-v"}, {"--low", "-v"}} {
		var so, se bytes.Buffer
		code := run(args, &so, &se)
		out, err := exec.Command(sd, args...).Output()
		wcode := 0
		if err != nil {
			wcode = err.(*exec.ExitError).ExitCode()
		}
		if so.String() != string(out) || code != wcode {
			t.Errorf("%q: ours %d %q, systemd %d %q", args, code, so.String(), wcode, out)
		}
	}
}
