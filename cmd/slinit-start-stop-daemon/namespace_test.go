package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// startSleeper runs bin, a copy of this test binary, in sleeper mode and
// waits until /proc names it.
func startSleeper(t *testing.T, bin string, sys *syscall.SysProcAttr) int {
	t.Helper()
	cmd := exec.Command(bin)
	cmd.Env = append(os.Environ(), sleeperEnv+"=1")
	cmd.SysProcAttr = sys
	if err := cmd.Start(); err != nil {
		if sys != nil {
			t.Skipf("no new namespace here: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	pid := cmd.Process.Pid
	// The name is set, and Start returns, a moment before the new
	// program's arguments are there, and they are matched too.
	ready := func() bool {
		return commOf(pid) == commName(filepath.Base(bin)) && slices.Equal(readArgv(pid), []string{bin})
	}
	for deadline := time.Now().Add(10 * time.Second); !ready(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d is not %s", pid, bin)
		}
	}
	return pid
}

// copySelf copies this test binary to path.
func copySelf(t *testing.T, path string) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	data, err := os.ReadFile(self)
	if err != nil {
		t.Skip(err)
	}
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestScanSkipsOtherPIDNamespaces: a host sees the processes of its
// containers, and --exec or --name took one of them for the daemon.
// Only a pidfile can name one.
func TestScanSkipsOtherPIDNamespaces(t *testing.T) {
	bin := copySelf(t, filepath.Join(t.TempDir(), "nsdaemon"))
	here := startSleeper(t, bin, nil)
	there := startSleeper(t, bin, &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID})

	for _, m := range []MatchCriteria{
		{Exec: bin, UID: -1},
		{Name: "nsdaemon", UID: -1},
	} {
		got, err := FindMatchingPIDs(m)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, []int{here}) {
			t.Errorf("exec=%q name=%q matched %v, want only %d (%d is in another PID namespace)",
				m.Exec, m.Name, got, here, there)
		}
	}

	pidfile := filepath.Join(t.TempDir(), "svc.pid")
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(there)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := FindMatchingPIDs(MatchCriteria{Exec: bin, PidFile: pidfile, UID: -1})
	if err != nil || !slices.Equal(got, []int{there}) {
		t.Errorf("pidfile: got %v, %v; want %d", got, err, there)
	}
}

func TestPIDNamespaceDepth(t *testing.T) {
	for status, want := range map[string]int{
		"Name:\tx\nNSpid:\t812\nThreads:\t1\n":     1,
		"Name:\tx\nNSpid:\t812\t1\nThreads:\t1\n":  2,
		"Name:\tx\nNSpid:\t812\t9\t1\nThreads:\t1": 3,
		"Name:\tx\n": 0,
	} {
		if got := pidNamespaceDepth([]byte(status)); got != want {
			t.Errorf("pidNamespaceDepth(%q) = %d, want %d", status, got, want)
		}
	}
}

// TestExecPathOfAnotherFile: the path /proc/PID/exe gives is the one in
// the process's own mount namespace. While that file exists, the file
// decides, not its name.
func TestExecPathOfAnotherFile(t *testing.T) {
	dir := t.TempDir()
	want := filepath.Join(dir, "daemon")
	other := filepath.Join(dir, "other")
	for _, p := range []string{want, other} {
		if err := os.WriteFile(p, []byte(p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	m := MatchCriteria{Exec: want, UID: -1}.prepare()
	for _, tc := range []struct {
		link, image string
		want        bool
	}{
		{want, want, true},
		{"/elsewhere/daemon", want, true}, // merged /usr
		{want, other, false},              // same name, another file
		{want + " (deleted)", other, true},
		{other + " (deleted)", other, false},
	} {
		if got := sameExecutable(m, tc.link, tc.image); got != tc.want {
			t.Errorf("sameExecutable(link %q, image %q) = %v, want %v", tc.link, tc.image, got, tc.want)
		}
	}
}
