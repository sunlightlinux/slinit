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

// The daemon gets 022 and an environment without the init script's
// variables, not what the caller happened to have.
func TestDaemonEnvAndUmask(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	defer syscall.Umask(syscall.Umask(0o077))
	t.Setenv("HOME", "/home/someone")
	t.Setenv("RC_SVCNAME", "web")
	out := filepath.Join(t.TempDir(), "out")
	_, exited, err := startDaemon(Options{Exec: sh, User: strconv.Itoa(os.Getuid()), Stdout: out,
		Args: []string{"-c", `echo "$(umask) $HOME ${RC_SVCNAME-none}"`}})
	if err != nil {
		t.Fatal(err)
	}
	<-exited
	got, err := os.ReadFile(out)
	if want := "0022 " + me.HomeDir + " none"; err != nil || strings.TrimSpace(string(got)) != want {
		t.Errorf("the daemon has %q, %v; want %q", got, err, want)
	}
}
