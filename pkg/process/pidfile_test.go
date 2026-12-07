package process

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestReadPIDFileValid(t *testing.T) {
	// Write a live child's PID to a temp file (not our own: a pid file
	// naming the service manager itself is refused).
	dir := t.TempDir()
	path := filepath.Join(dir, "test.pid")

	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { child.Process.Kill(); child.Wait() }()
	myPID := child.Process.Pid
	if err := os.WriteFile(path, []byte(strconv.Itoa(myPID)+"\n"), 0644); err != nil {
		t.Fatalf("failed to write PID file: %v", err)
	}

	pid, result, err := ReadPIDFile(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result != PIDResultOK {
		t.Errorf("expected PIDResultOK, got %v", result)
	}
	if pid != myPID {
		t.Errorf("expected PID %d, got %d", myPID, pid)
	}
}

func TestReadPIDFileInvalidContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.pid")

	if err := os.WriteFile(path, []byte("not-a-number\n"), 0644); err != nil {
		t.Fatalf("failed to write PID file: %v", err)
	}

	_, result, _ := ReadPIDFile(path)
	if result != PIDResultFailed {
		t.Errorf("expected PIDResultFailed for invalid content, got %v", result)
	}
}

func TestReadPIDFileNonexistentPID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.pid")

	// Use a very high PID that almost certainly doesn't exist
	if err := os.WriteFile(path, []byte("4194304\n"), 0644); err != nil {
		t.Fatalf("failed to write PID file: %v", err)
	}

	pid, result, _ := ReadPIDFile(path)
	if result != PIDResultTerminated {
		t.Errorf("expected PIDResultTerminated for nonexistent PID, got %v", result)
	}
	if pid != 4194304 {
		t.Errorf("expected PID 4194304, got %d", pid)
	}
}

func TestReadPIDFileNotFound(t *testing.T) {
	_, result, err := ReadPIDFile("/nonexistent/path/test.pid")
	if result != PIDResultFailed {
		t.Errorf("expected PIDResultFailed for missing file, got %v", result)
	}
	if err == nil {
		t.Error("expected error for missing file")
	}
}

// A FIFO at the pid-file path used to block the open, and with it PID 1
// (ReadPIDFile runs under the service set's lock), until something
// opened the write end.
func TestReadPIDFileFIFODoesNotBlock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.pid")
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	type res struct {
		result PIDResult
		err    error
	}
	done := make(chan res, 1)
	go func() {
		_, r, err := ReadPIDFile(path)
		done <- res{r, err}
	}()
	select {
	case r := <-done:
		if r.result != PIDResultFailed || r.err == nil {
			t.Errorf("FIFO pid file: result %v err %v, want PIDResultFailed with an error", r.result, r.err)
		}
	case <-time.After(2 * time.Second):
		// Unblock the reader so the test can finish.
		if w, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			w.Close()
		}
		<-done
		t.Fatal("ReadPIDFile blocked on a FIFO")
	}
}

// TestPIDFileInsecure: matching on nothing but a pidfile someone
// else owns lets that someone pick the pid we signal as root. As in
// Debian's start-stop-daemon (dpkg 1.19.3), such a pidfile is only
// trusted with another criterion to cross-check the process.
// A regular file on procfs is the kernel's interface, not a pid file:
// it is refused before anything is read from it (reading /proc/kmsg
// would take the messages). /proc/sys/kernel/pid_max holds a number,
// so only the filesystem check can refuse it.
func TestReadPIDFileRefusesKernelAPIFS(t *testing.T) {
	const p = "/proc/sys/kernel/pid_max"
	if _, err := os.Stat(p); err != nil {
		t.Skipf("no %s: %v", p, err)
	}
	_, res, err := ReadPIDFile(p)
	if res != PIDResultFailed || err == nil || !strings.Contains(err.Error(), "kernel API filesystem") {
		t.Fatalf("ReadPIDFile(%s) = %v, %v; want a kernel API filesystem refusal", p, res, err)
	}
	for _, m := range []int64{unix.EXT4_SUPER_MAGIC, unix.TMPFS_MAGIC, unix.BTRFS_SUPER_MAGIC,
		unix.XFS_SUPER_MAGIC, unix.OVERLAYFS_SUPER_MAGIC, unix.NFS_SUPER_MAGIC, unix.RAMFS_MAGIC} {
		if kernelAPIFS(m) {
			t.Errorf("kernelAPIFS(%#x) = true for a regular filesystem", m)
		}
	}
}

func TestPIDFileInsecure(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		uid, gid, mode       uint32
		pidfileOnly, wantBad bool
	}{
		{"root-owned 0644", 0, 0, 0o644, true, false},
		{"own 0644", 1000, 1000, 0o644, true, false},
		{"daemon-owned, pidfile only", 107, 0, 0o644, true, true},
		{"daemon-owned, with --exec", 107, 0, 0o644, false, false},
		{"group-writable foreign group", 0, 107, 0o664, true, true},
		{"group-writable root group", 0, 0, 0o664, true, false},
		{"world-writable, with --exec", 0, 0, 0o666, false, true},
	} {
		st := &syscall.Stat_t{Uid: tc.uid, Gid: tc.gid, Mode: syscall.S_IFREG | tc.mode}
		bad := PIDFileInsecure(st, 1000, 1000, tc.pidfileOnly) != ""
		if bad != tc.wantBad {
			t.Errorf("%s: insecure=%v, want %v", tc.name, bad, tc.wantBad)
		}
	}
}
