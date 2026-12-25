package main

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The daemon gets 022, or what the caller has beyond it, and an environment without the init script's
// variables.
func TestDaemonEnvAndUmask(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	defer syscall.Umask(syscall.Umask(0o022))
	t.Setenv("HOME", "/home/someone")
	t.Setenv("RC_SVCNAME", "web")
	loose := uint32(0o022)
	for _, tc := range []struct {
		caller int
		given  *uint32
		want   string
	}{{0, nil, "0022"}, {0o077, nil, "0077"}, {0o077, &loose, "0022"}} {
		out := filepath.Join(t.TempDir(), "out")
		syscall.Umask(tc.caller)
		_, exited, err := startDaemon(Options{Exec: sh, User: strconv.Itoa(os.Getuid()), Stdout: out, Umask: tc.given,
			Args: []string{"-c", `echo "$(umask) $HOME ${RC_SVCNAME-none}"`}})
		if now := syscall.Umask(0o022); now != tc.caller {
			t.Errorf("our own umask is %#o after the start, want %#o", now, tc.caller)
		}
		if err != nil {
			t.Fatal(err)
		}
		<-exited
		got, err := os.ReadFile(out)
		if want := tc.want + " " + me.HomeDir + " none"; err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("caller %#o, --umask %v: the daemon has %q, %v; want %q", tc.caller, tc.given != nil, got, err, want)
		}
	}
}
