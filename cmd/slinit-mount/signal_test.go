package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain runs the daemon itself when the test binary is started by
// startDaemon, so its signal handling is tested as it ships.
func TestMain(m *testing.M) {
	if os.Getenv("SLINIT_MOUNT_TEST_DAEMON") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// syncBuffer is what the daemon's stderr is collected in.
type syncBuffer struct {
	path string
}

func (b syncBuffer) String() string {
	data, _ := os.ReadFile(b.path)
	return string(data)
}

// startDaemon starts slinit-mount on one unit that waits for a service
// of a slinit that is not there: it sets up no autofs mount, so it needs
// no privilege, and sits in the event loop with the default 60 s between
// expiry sweeps.
func startDaemon(t *testing.T) (*exec.Cmd, syncBuffer) {
	t.Helper()
	dir := t.TempDir()
	unit := "what = none\nwhere = " + filepath.Join(dir, "mnt") + "\ntype = tmpfs\nafter: nosuch\n"
	if err := os.WriteFile(filepath.Join(dir, "x.mount"), []byte(unit), 0o644); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(dir, "stderr")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logFile.Close()
	cmd := exec.Command(os.Args[0], "-d", dir, "-f", "-p", filepath.Join(dir, "nosock"))
	cmd.Env = append(os.Environ(), "SLINIT_MOUNT_TEST_DAEMON=1")
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	out := syncBuffer{logPath}
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(out.String(), "entering event loop") {
		if time.Now().After(deadline) {
			t.Fatalf("daemon did not reach its event loop:\n%s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Let the main goroutine settle in epoll_wait.
	time.Sleep(200 * time.Millisecond)
	return cmd, out
}

// The loop waits in epoll_wait and looked at its signal channel only
// when that returned. A signal makes it return only when the kernel
// happens to deliver it to the thread waiting there, and Go's signals go
// to any thread: SIGTERM was acted on at the next expiry tick, up to 60
// seconds later, by which time a stop timeout had long sent SIGKILL and
// the autofs mounts were left behind without a daemon.
func TestSIGTERMStopsTheDaemonAtOnce(t *testing.T) {
	cmd, out := startDaemon(t)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("daemon exit: %v", err)
		}
		if !strings.Contains(out.String(), "shutdown complete") {
			t.Errorf("daemon did not shut down in order:\n%s", out)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("daemon still running 5 s after SIGTERM:\n%s", out)
	}
}

// SIGHUP waited for the next tick the same way.
func TestSIGHUPReloadsAtOnce(t *testing.T) {
	cmd, out := startDaemon(t)
	for i := 0; i < 2; i++ {
		before := strings.Count(out.String(), "reload complete")
		if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for strings.Count(out.String(), "reload complete") == before {
			if time.Now().After(deadline) {
				t.Fatalf("SIGHUP %d: no reload within 5 s:\n%s", i+1, out)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}
