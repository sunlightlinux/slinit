package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// TestStopWithoutPtrace: once its daemon has another user, the
// supervisor's /proc/PID/exe cannot be read without CAP_SYS_PTRACE.
// --stop and --signal gave up there ("cannot verify supervisor").
func TestStopWithoutPtrace(t *testing.T) {
	bin := buildBinary(t)
	old := readExe
	readExe = func(int) (string, error) { return "", os.ErrPermission }
	t.Cleanup(func() { readExe = old })

	pidfile := filepath.Join(t.TempDir(), "svc.pid")
	super, daemon := startSupervised(t, bin, pidfile, "/bin/sleep", "--", "60")
	if code := cmdSignal(Options{PidFile: pidfile, Signal: syscall.SIGCONT}); code != exitOK {
		t.Errorf("--signal: exit %d, want 0", code)
	}
	if code := cmdStart(Options{PidFile: pidfile, Exec: "/bin/sleep"}); code != exitAlready {
		t.Errorf("a second --start: exit %d, want %d", code, exitAlready)
	}
	if code := cmdStop(Options{PidFile: pidfile}); code != exitOK {
		t.Errorf("--stop: exit %d, want 0", code)
	}
	if !waitExit(super, 5*time.Second) || !waitExit(daemon, 5*time.Second) {
		t.Errorf("supervisor %d or daemon %d still running", super, daemon)
	}

	// A pid that something else has by now is not signalled.
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	defer func() { _ = cmd.Process.Kill(); <-exited }()
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := cmdStop(Options{PidFile: pidfile}); code != exitStalePidfile {
		t.Errorf("--stop with a stale pidfile: exit %d, want %d", code, exitStalePidfile)
	}
	select {
	case <-exited:
		t.Error("--stop signalled a process that is no supervisor")
	default:
	}
}
