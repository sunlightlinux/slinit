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

// An id that does not fit is not cut to one that does: 4294967296 is not
// root, and 4294967295 is "no change" to the kernel.
func TestIDsOutOfRangeAreRefused(t *testing.T) {
	for _, s := range []string{"4294967296", "4294967295", "-1", "-5"} {
		if id, err := lookupUID(s); err == nil {
			t.Errorf("uid %s accepted as %d", s, id)
		}
		if id, err := lookupGID(s); err == nil {
			t.Errorf("gid %s accepted as %d", s, id)
		}
	}
	if id, err := lookupUID("4294967294"); err != nil || id != 4294967294 {
		t.Errorf("uid 4294967294: %d, %v", id, err)
	}
}

// --chuid "$USER_OF_SERVICE" with the variable unset started the daemon
// as the caller, root.
func TestAnEmptyUserIsRefused(t *testing.T) {
	for _, args := range [][]string{
		{"-S", "-x", "/x", "--chuid", ""}, {"-S", "-x", "/x", "--user", ""},
		{"-S", "-x", "/x", "--chuid", ":daemon"}, {"-S", "-x", "/x", "--group", ""},
		{"-S", "-x", "/x", "--chuid="},
	} {
		if opts, _, err := parseArgs(args); err == nil {
			t.Errorf("%q accepted: chuid %q user %q group %q", args, opts.ChUID, opts.MatchUser, opts.Group)
		}
	}
}

func TestAnEmptyAttachedValueDoesNotTakeTheNextArgument(t *testing.T) {
	opts, _, err := parseArgs([]string{"--stop", "--pidfile=", "--name", "foo"})
	if err != nil || opts.PidFile != "" || opts.Name != "foo" {
		t.Errorf("pidfile %q name %q, %v; want \"\" and foo", opts.PidFile, opts.Name, err)
	}
}
