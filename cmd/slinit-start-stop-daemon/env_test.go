package main

import (
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// TestChildEnv: a daemon started with --user had the HOME and USER of
// whoever called, root's, and the variables of the init script.
func TestChildEnv(t *testing.T) {
	root, err := user.LookupId("0")
	if err != nil {
		t.Skip(err)
	}
	t.Setenv("HOME", "/home/admin")
	t.Setenv("RC_SVCNAME", "web")
	for _, opts := range []Options{{ChUID: "0:0"}, {MatchUser: "0:0"}, {ChUID: root.Username, MatchUser: "nobody"}} {
		opts.Env = []string{"A=b"}
		env := childEnv(opts)
		if !slices.Contains(env, "HOME="+root.HomeDir) || slices.Contains(env, "HOME=/home/admin") {
			t.Errorf("--chuid %q --user %q: HOME is not that user's", opts.ChUID, opts.MatchUser)
		}
		if slices.Contains(env, "RC_SVCNAME=web") || env[len(env)-1] != "A=b" {
			t.Errorf("--chuid %q --user %q: RC_SVCNAME is there, or --env is not", opts.ChUID, opts.MatchUser)
		}
	}
}

// The daemon's umask is 022 unless --umask says otherwise, not that of
// the shell that calls.
func TestChildUmask(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	defer syscall.Umask(syscall.Umask(0o077))
	t.Setenv("RC_SVCNAME", "web")
	own := uint32(0o027)
	for want, umask := range map[string]*uint32{"0022": nil, "0027": &own} {
		out := filepath.Join(t.TempDir(), "out")
		if _, _, err := spawn(sh, []string{sh, "-c", `echo "$(umask)$RC_SVCNAME"`}, Options{Stdout: out, Umask: umask}); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(out)
		if err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("umask and RC_SVCNAME: %q, %v; want %s and none", got, err, want)
		}
	}
	if now := syscall.Umask(0o077); now != 0o077 {
		t.Errorf("our own umask is now %#o", now)
	}
}
