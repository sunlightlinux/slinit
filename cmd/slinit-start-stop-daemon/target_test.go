package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
)

func targetOf(t *testing.T, pid int) target {
	t.Helper()
	tg, ok := openTarget(pid)
	if !ok {
		t.Fatalf("no process %d", pid)
	}
	t.Cleanup(tg.close)
	return tg
}

func startSleep(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(sleepBinary(t), "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd
}

// A daemon whose parent does not reap it has exited all the same; --stop
// used to signal the zombie through its whole schedule and fail.
func TestStopSucceedsOnADaemonNobodyReaps(t *testing.T) {
	cmd := startSleep(t) // reaped only in the cleanup
	pidfile := filepath.Join(t.TempDir(), "svc.pid")
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(cmd.Process.Pid)), 0o644); err != nil {
		t.Fatal(err)
	}
	code := cmdStop(Options{PidFile: pidfile, Signal: syscall.SIGTERM, Retry: "TERM/10", Quiet: true})
	if code != exitOK {
		t.Errorf("cmdStop = %d for a daemon that exited, want %d", code, exitOK)
	}
	if _, err := os.Stat(pidfile); !os.IsNotExist(err) {
		t.Errorf("the pidfile is left: %v", err)
	}
}

// The process is signalled by its pidfd: once it is gone, whatever has
// its pid now is not.
func TestTargetDoesNotSignalAReusedPid(t *testing.T) {
	first, second := startSleep(t), startSleep(t)
	tg := targetOf(t, first.Process.Pid)
	if tg.fd < 0 {
		t.Skip("no pidfds here")
	}
	_ = first.Process.Kill()
	_ = first.Wait()
	tg.pid = second.Process.Pid // as if the pid had been given out again

	if err := tg.signal(syscall.SIGKILL); err != syscall.ESRCH {
		t.Errorf("signal to a process that is gone: %v, want ESRCH", err)
	}
	if tg.alive() {
		t.Error("a process that is gone is reported alive")
	}
	if !targetOf(t, second.Process.Pid).alive() {
		t.Error("the process that has the pid now was signalled")
	}
}
