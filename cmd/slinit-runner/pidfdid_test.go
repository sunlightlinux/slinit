package main

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

// The id is the pidfd's inode on pidfs, stable for the process and
// different from another process's.
func TestSelfPidfdID(t *testing.T) {
	id, ok := selfPidfdID()
	if !ok {
		t.Skip("no pidfs on this kernel")
	}
	again, _ := selfPidfdID()
	if id == 0 || id != again {
		t.Errorf("ids %d then %d, want one stable non-zero id", id, again)
	}
	fd, err := unix.PidfdOpen(os.Getppid(), 0)
	if err != nil {
		t.Skip(err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		t.Fatal(err)
	}
	if st.Ino == id {
		t.Error("the parent has the same pidfd id")
	}
}
