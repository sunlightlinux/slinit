package util

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// The tools that print what a script saves fail when a full disk loses
// it, and a closed pipe still ends them with SIGPIPE.
func TestToolsReportLostOutput(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the tools")
	}
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip(err)
	}
	defer full.Close()
	bin := t.TempDir()
	svc := t.TempDir()
	if err := os.WriteFile(filepath.Join(svc, "boot"), []byte("type = internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run := func(stdout *os.File, tool string, args ...string) (*os.ProcessState, string) {
		cmd := exec.Command(filepath.Join(bin, tool), args...)
		cmd.Env = []string{"SLINIT_MACHINES_DIR=" + svc + "/none"}
		var errs strings.Builder
		cmd.Stdout, cmd.Stderr = stdout, &errs
		var ee *exec.ExitError
		if err := cmd.Run(); err != nil && !errors.As(err, &ee) {
			t.Fatal(err)
		}
		return cmd.ProcessState, errs.String()
	}
	for _, c := range [][]string{
		{"slinit-escape", "a b"}, {"slinit-escape", "--version"},
		{"slinit-delta", "--help"}, {"slinit-delta", "--version"},
		{"slinit-loginctl", "--help"}, {"slinit-loginctl", "--version"},
		{"slinit-hostnamectl", "--help"}, {"slinit-hostnamectl", "--version"},
		{"slinit-timedatectl", "--help"}, {"slinit-timedatectl", "--version"},
		{"slinit-localectl", "--help"}, {"slinit-localectl", "--version"},
		{"slinit-machinectl", "list"}, {"slinit-machinectl", "help"},
		{"slinit-check", "-d", svc}, {"slinit-check", "--help"},
	} {
		tool, args := c[0], c[1:]
		if _, err := os.Stat(filepath.Join(bin, tool)); err != nil {
			if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/"+tool).CombinedOutput(); err != nil {
				t.Fatalf("go build %s: %v\n%s", tool, err, out)
			}
		}
		if st, errs := run(nil, tool, args...); st.ExitCode() != 0 {
			t.Errorf("%q: exit %d, %s", c, st.ExitCode(), errs)
		}
		if st, errs := run(full, tool, args...); st.ExitCode() != 1 || !strings.Contains(errs, "no space left") {
			t.Errorf("%q to a full disk: exit %d, %q", c, st.ExitCode(), errs)
		}
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
		st, errs := run(w, tool, args...)
		w.Close()
		if ws := st.Sys().(syscall.WaitStatus); !ws.Signaled() || ws.Signal() != syscall.SIGPIPE {
			t.Errorf("%q to a closed pipe: %v, %q; want SIGPIPE", c, st, errs)
		}
	}
}
