package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A command without a slash is found in the PATH the service gets when
// slinit has none of its own, as under PID 1.
func TestBareCommandFoundInTheServicesPath(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	if err := os.WriteFile(filepath.Join(dir, "ownpath-probe"), []byte("#!/bin/sh\necho \"$1\" >"+out+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	env := []string{"PATH=/nonexistent", "PATH=relative::" + dir}

	_, exit, err := StartProcess(ExecParams{Command: []string{"ownpath-probe", "service"}, Env: env})
	if err != nil {
		t.Fatalf("StartProcess: %v", err)
	}
	if e := <-exit; e.Status.ExitStatus() != 0 {
		t.Errorf("exit %+v", e)
	}
	if b, _ := os.ReadFile(out); string(b) != "service\n" {
		t.Errorf("the command wrote %q", b)
	}

	cmd := exec.Command("ownpath-probe", "hook")
	cmd.Env = env
	if err := RunAdhoc(cmd); err != nil {
		t.Errorf("RunAdhoc: %v", err)
	}
	if b, _ := os.ReadFile(out); string(b) != "hook\n" {
		t.Errorf("the hook wrote %q", b)
	}
}

func TestFindInOwnPathLeavesTheRest(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "plain"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sh"), nil, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Dir(dir))
	for _, c := range []struct{ name, path string }{
		{"plain", dir}, {"ownpath-none", dir}, {"sh", filepath.Base(dir)}, {"./sh", dir},
	} {
		t.Setenv("PATH", "")
		cmd := exec.Command(c.name)
		cmd.Env = []string{"PATH=" + c.path}
		was := cmd.Path
		findInOwnPath(cmd, c.name)
		if cmd.Path != was {
			t.Errorf("%s in PATH=%s became %s", c.name, c.path, cmd.Path)
		}
	}
	// What slinit's own PATH leads to is not replaced.
	t.Setenv("PATH", "/usr/bin:/bin")
	cmd := exec.Command("sh")
	cmd.Env = []string{"PATH=" + dir}
	findInOwnPath(cmd, "sh")
	if strings.HasPrefix(cmd.Path, dir) {
		t.Errorf("sh became %s", cmd.Path)
	}
}
