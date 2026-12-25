package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

// startAs runs this test binary, asleep, as argv0 and returns its pidfile.
func startAs(t *testing.T, binary, argv0 string, args ...string) (pid int, pidfile string) {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Args[0] = argv0
	cmd.Env = []string{sleeperEnv + "=1"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	// Start can return just before the new program's arguments are there.
	for end := time.Now().Add(10 * time.Second); !slices.Equal(readArgv(cmd.Process.Pid), append([]string{argv0}, args...)); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s does not run as %q", binary, argv0)
		}
	}
	pidfile = filepath.Join(t.TempDir(), "d.pid")
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid, pidfile
}

func found(t *testing.T, m MatchCriteria) bool {
	t.Helper()
	m.UID = -1
	pids, err := FindMatchingPIDs(m)
	if err != nil {
		t.Fatal(err)
	}
	return len(pids) == 1
}

// /sbin/syslogd -> /bin/busybox: the daemon was started and could never be
// stopped, as /proc/PID/exe says /bin/busybox for every applet.
func TestPidfileOfAMultiCallApplet(t *testing.T) {
	multicall, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	applet := filepath.Join(dir, "syslogd")
	if err := os.Symlink(multicall, applet); err != nil {
		t.Fatal(err)
	}
	pid, pidfile := startAs(t, multicall, applet)
	if !found(t, MatchCriteria{Exec: applet, PidFile: pidfile}) {
		t.Error("the applet its pidfile names is not found")
	}
	if processMatches(pid, MatchCriteria{Exec: applet, UID: -1}) {
		t.Error("matched by its name alone, without a pidfile")
	}
	// The binary was upgraded: the running one has no name any more.
	old := filepath.Join(dir, "old")
	next := filepath.Join(dir, "multicall")
	copySelf(t, next)
	copySelf(t, old)
	upgraded := filepath.Join(dir, "klogd")
	if err := os.Symlink(next, upgraded); err != nil {
		t.Fatal(err)
	}
	_, pidfile = startAs(t, next, upgraded)
	if err := os.Rename(old, next); err != nil {
		t.Fatal(err)
	}
	if !found(t, MatchCriteria{Exec: upgraded, PidFile: pidfile}) {
		t.Error("the applet is not found after an upgrade of its binary")
	}
	_, other := startAs(t, multicall, "/sbin/getty")
	if found(t, MatchCriteria{Exec: applet, PidFile: other}) {
		t.Error("another applet of the same binary matched")
	}
}

// Without CAP_SYS_PTRACE root cannot read the exe link of a daemon that
// runs as another user.
func TestPidfileWhereExeIsNotReadable(t *testing.T) {
	old := readExeLink
	defer func() { readExeLink = old }()
	readExeLink = func(p string) (string, error) {
		return "", &os.PathError{Op: "readlink", Path: p, Err: os.ErrPermission}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const daemon = "/usr/sbin/slinit-test-no-such-daemon"
	pid, pidfile := startAs(t, self, daemon)
	if !found(t, MatchCriteria{Exec: daemon, PidFile: pidfile}) {
		t.Error("the daemon its pidfile names is not found")
	}
	if found(t, MatchCriteria{Exec: "/usr/sbin/other", PidFile: pidfile}) {
		t.Error("a process of another name matched")
	}
	if processMatches(pid, MatchCriteria{Exec: daemon, UID: -1}) {
		t.Error("matched by its name alone, without a pidfile")
	}
}
