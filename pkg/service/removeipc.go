package service

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// removeIPCForUID removes the SysV IPC objects, POSIX shared memory and
// POSIX message queues owned by the given UID. Mirrors systemd's
// RemoveIPC= semantics (clean_ipc_by_uid): called after a service stops
// so a subsequent restart doesn't inherit stale IPC state from the
// previous instance. UID 0 (root) is skipped — cleaning root-owned IPC
// would hit shared system state (dbus, X server, etc.).
//
// Best-effort by design: a file races-removed between Readdir and
// Remove is ignored (ENOENT is fine); errors on individual objects
// don't abort the sweep. Leaving some IPC behind is preferable to
// skipping the whole cleanup on the first failure.
func removeIPCForUID(uid uint32) {
	if uid == 0 {
		return
	}
	for _, dir := range posixIPCDirs {
		sweepPosixIPC(dir, uid)
	}
	for _, t := range sysvTables {
		sweepSysVTable(filepath.Join(sysvIPCDir, t.file), t, uid)
	}
}

// posixIPCDirs and sysvIPCDir are where the objects are listed.
// Variables for the tests.
var (
	posixIPCDirs = []string{"/dev/shm", "/dev/mqueue"}
	sysvIPCDir   = "/proc/sysvipc"
)

// sweepPosixIPC removes what uid owns directly under dir. /dev/shm is
// world-writable, so a symbolic link there is judged by its own owner and
// never followed: PID 1 would otherwise stat whatever path any user chose.
func sweepPosixIPC(dir string, uid uint32) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		full := filepath.Join(dir, e.Name())
		info, err := os.Lstat(full)
		if err != nil {
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != uid {
			continue
		}
		_ = os.Remove(full)
	}
}

// sysvTable describes a /proc/sysvipc table. The three differ: the owner
// is column 4 (0-indexed) in sem only. In shm that column is the PID of
// the creator and in msg the bytes queued, and the owner is column 7.
type sysvTable struct {
	file     string
	uid      int // column of the owner
	attached int // column of the attach count, 0 for none
	rmid     func(id int)
}

var sysvTables = []sysvTable{
	{"shm", 7, 6, rmidShm},
	{"msg", 7, 0, rmidMsg},
	{"sem", 4, 0, rmidSem},
}

// sweepSysVTable destroys every object in the table at path that uid owns.
// The id is column 1. A shared memory segment a process still has attached
// is in use, and stays, as with systemd.
func sweepSysVTable(path string, t sysvTable, uid uint32) {
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	lines := strings.Split(string(data), "\n")
	want := strconv.FormatUint(uint64(uid), 10)
	for _, ln := range lines[1:] { // the first is the header
		fields := strings.Fields(ln)
		if len(fields) <= t.uid || fields[t.uid] != want {
			continue
		}
		if t.attached != 0 && fields[t.attached] != "0" {
			continue
		}
		if id, err := strconv.Atoi(fields[1]); err == nil {
			t.rmid(id)
		}
	}
}

// rmidShm/rmidMsg/rmidSem invoke shmctl(IPC_RMID), msgctl(IPC_RMID),
// semctl(IPC_RMID). unix has SYS_SHMCTL/SYS_MSGCTL/SYS_SEMCTL constants;
// call them directly rather than depending on a per-arch typed wrapper.
func rmidShm(id int) {
	unix.Syscall(unix.SYS_SHMCTL, uintptr(id), unix.IPC_RMID, 0)
}

func rmidMsg(id int) {
	unix.Syscall(unix.SYS_MSGCTL, uintptr(id), unix.IPC_RMID, 0)
}

func rmidSem(id int) {
	// semctl signature is semctl(semid, semnum, cmd, arg); semnum
	// ignored for IPC_RMID.
	unix.Syscall(unix.SYS_SEMCTL, uintptr(id), 0, unix.IPC_RMID)
}
