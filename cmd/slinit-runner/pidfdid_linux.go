package main

import (
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// pidfsMagic is PID_FS_MAGIC, the f_type of a pidfd on a kernel with
// pidfs (6.9).
const pidfsMagic = 0x50494446

// selfPidfdID is this process's pidfd inode id, systemd's
// pidfd_get_inode_id_self: the inode number of a pidfd on pidfs, which
// is unique for the life of the system. Only on 64-bit, where st_ino
// holds the whole id; false where there is no pidfs or no pidfd_open.
func selfPidfdID() (uint64, bool) {
	if strconv.IntSize != 64 {
		return 0, false
	}
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	if err != nil {
		return 0, false
	}
	defer unix.Close(fd)
	var sfs unix.Statfs_t
	if unix.Fstatfs(fd, &sfs) != nil || int64(sfs.Type) != pidfsMagic {
		return 0, false
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil {
		return 0, false
	}
	return st.Ino, true
}
