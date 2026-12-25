package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// hideExe makes /proc/PID/exe unreadable, as it is for a daemon of
// another user without CAP_SYS_PTRACE.
func hideExe(t *testing.T) {
	t.Helper()
	old := readExe
	readExe = func(int) (string, error) { return "", os.ErrPermission }
	t.Cleanup(func() { readExe = old })
}

// TestExecWithoutPtrace: root in a container may signal a daemon that
// runs as another user, but not read its /proc/PID/exe. --exec matched
// nothing: --stop left the daemon running and --start ran one more.
func TestExecWithoutPtrace(t *testing.T) {
	dir := t.TempDir()
	bin := copySelf(t, filepath.Join(dir, "hiddendaemon-long"))
	if err := os.Mkdir(filepath.Join(dir, "other"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := copySelf(t, filepath.Join(dir, "other", "hiddendaemon-long"))
	pid := startSleeper(t, bin, nil)
	pidfile := filepath.Join(dir, "svc.pid")
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hideExe(t)
	for _, tc := range []struct {
		exec, pidfile string
		want          []int
	}{
		{bin, "", []int{pid}},
		{bin, pidfile, []int{pid}},
		{other, "", nil}, // the same name, another path
		{filepath.Join(dir, "nope"), pidfile, nil},
	} {
		got, err := FindMatchingPIDs(MatchCriteria{Exec: tc.exec, PidFile: tc.pidfile, UID: -1})
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("--exec %s --pidfile %q matched %v, %v; want %v", tc.exec, tc.pidfile, got, err, tc.want)
		}
	}
}

// The same for a script: what it was called as names the interpreter.
func TestScriptWithoutPtrace(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "scriptdaemon")
	if err := os.WriteFile(script, []byte("#!/usr/bin/env sh\necho ready\nread x\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pid := startReady(t, script)
	pidfile := filepath.Join(dir, "svc.pid")
	if err := os.WriteFile(pidfile, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	hideExe(t)
	got, err := FindMatchingPIDs(MatchCriteria{Exec: script, PidFile: pidfile, UID: -1})
	if err != nil || !slices.Equal(got, []int{pid}) {
		t.Errorf("matched %v, %v; want %d", got, err, pid)
	}
}
