package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// With nothing but a pidfile to go by, a symlink in a directory others
// can write says nothing about who chose the pid, whoever owns the file
// it leads to.
func TestPidfileOnlyRefusesAPlantedSymlink(t *testing.T) {
	pid := startSleep(t).Process.Pid
	mine, open := t.TempDir(), t.TempDir()
	// Under umask 002 the group could write it, and the link be refused.
	if err := os.Chmod(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(mine, "other.pid")
	writeFile(t, other, strconv.Itoa(pid)+"\n", 0o644)

	kept := filepath.Join(mine, "link.pid")
	if err := os.Symlink("other.pid", kept); err != nil {
		t.Fatal(err)
	}
	if pids, err := FindMatchingPIDs(MatchCriteria{PidFile: kept, UID: -1}); err != nil || len(pids) != 1 {
		t.Errorf("a link in a directory of ours: %v, %v; want %d", pids, err, pid)
	}

	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(open, "svc.pid")
	if err := os.Symlink(other, planted); err != nil {
		t.Fatal(err)
	}
	if pids, err := FindMatchingPIDs(MatchCriteria{PidFile: planted, UID: -1}); err == nil {
		t.Errorf("a link in a directory anyone can write was followed to %v", pids)
	}
}

func TestPidfileIsReadUpToALimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "svc.pid")
	writeFile(t, path, strings.Repeat(" ", 1<<20)+"4242\n", 0o644)
	if pid, err := readPIDFile(path); err != nil || pid != 0 {
		t.Errorf("pid %d, %v from behind a megabyte of blanks; want none", pid, err)
	}
}
