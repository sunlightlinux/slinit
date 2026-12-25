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

// The daemon's umask is 022 or what the caller's takes away beyond that;
// --umask decides alone. The caller's own is as before.
func TestChildUmask(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	before := syscall.Umask(0o022)
	defer syscall.Umask(before)
	t.Setenv("RC_SVCNAME", "web")
	loose := uint32(0o022)
	for _, tc := range []struct {
		caller int
		given  *uint32
		want   string
	}{{0, nil, "0022"}, {0o002, nil, "0022"}, {0o027, nil, "0027"}, {0o077, nil, "0077"}, {0o077, &loose, "0022"}} {
		out := filepath.Join(t.TempDir(), "out")
		syscall.Umask(tc.caller)
		_, _, err := spawn(sh, []string{sh, "-c", `echo "$(umask)$RC_SVCNAME"`}, Options{Stdout: out, Umask: tc.given})
		if now := syscall.Umask(0o022); now != tc.caller {
			t.Errorf("our own umask is %#o after the start, want %#o", now, tc.caller)
		}
		if err != nil {
			t.Fatal(err)
		}
		// Readable whatever the caller's umask was.
		if err := os.Chmod(out, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(out)
		if err != nil || strings.TrimSpace(string(got)) != tc.want {
			t.Errorf("caller %#o, --umask %v: umask and RC_SVCNAME %q, %v; want %s and none",
				tc.caller, tc.given != nil, got, err, tc.want)
		}
	}
}
