package main

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// What a logout leaves behind, and logind.conf's say in it.
//
// KillUserProcesses=, KillOnlyUsers= and KillExcludeUsers= decide whether
// the processes still in a session's scope when it ends are stopped the
// way TerminateSession stops them (stopScope): the tmux, the nohup'd
// job, the stray agent. RemoveIPC= decides whether the
// SysV IPC objects and POSIX shared memory and message queues a user
// owns are removed when their last session ends. All four were reported
// on the Manager as fixed values and none was read, so a logind.conf
// asking for them changed nothing.
//
// The decisions are systemd's (manager_shall_kill, user_finalize). The
// defaults are not: both clean-ups are off unless asked for. systemd
// removes IPC by default, but there the user's long-lived processes run
// under their own user manager and lingering keeps them; on slinit a
// user instance outliving the session would lose its shared memory on an
// upgrade, with no file edited to ask for that.

// systemUIDMax is the highest system uid, systemd's SYSTEM_UID_MAX:
// their IPC is never removed, a daemon's segments outliving a session it
// happened to open being the normal case.
const systemUIDMax = 999

// shallKill is systemd's manager_shall_kill: KillExcludeUsers= first
// (root when unset), then KillOnlyUsers= when set, then
// KillUserProcesses=.
func (c *buttonConfig) shallKill(user string) bool {
	exclude := c.KillExcludeUsers
	if exclude == nil {
		exclude = []string{"root"}
	}
	if slices.Contains(exclude, user) {
		return false
	}
	if len(c.KillOnlyUsers) > 0 {
		return slices.Contains(c.KillOnlyUsers, user)
	}
	return c.KillUserProcesses
}

// removeIPCAfterLogout runs removeIPC for a user whose last session has
// just ended, off the caller's path but under sessionMu, and only if the
// user has still no session: a quick re-login between the logout and
// this goroutine would otherwise lose the segments its new session's
// compositor or sound server has just made. Holding sessionMu keeps a
// new session from opening while the removal runs.
func (m *manager) removeIPCAfterLogout(uid uint32) {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	if userHasOtherSessionsLocked(uid, "") {
		return
	}
	removeIPC(uid)
}

// removeIPC removes what uid owns of SysV IPC, POSIX shared memory and
// POSIX message queues, as systemd's clean_ipc_by_uid. Failures are
// reported and skipped: a segment that will not go is no reason to
// stop removing the others.
func removeIPC(uid uint32) {
	for _, e := range removeSysVIPC(uid) {
		fmt.Fprintf(os.Stderr, "slinit-logind: RemoveIPC uid %d: %v\n", uid, e)
	}
	for _, dir := range posixIPCDirs {
		if err := removeOwnedUnder(dir, uid); err != nil {
			fmt.Fprintf(os.Stderr, "slinit-logind: RemoveIPC uid %d: %s: %v\n", uid, dir, err)
		}
	}
}

// sysvIPCDir and posixIPCDirs are where the objects are listed.
// Variables for the tests.
var (
	sysvIPCDir   = "/proc/sysvipc"
	posixIPCDirs = []string{"/dev/shm", "/dev/mqueue"}
)

// sysvKinds: the /proc/sysvipc file, the columns of the id, uid and
// cuid in it, and the call that removes one.
var sysvKinds = []struct {
	file          string
	id, uid, cuid int
	remove        func(id int) error
}{
	{"shm", 1, 7, 9, func(id int) error { _, err := unix.SysvShmCtl(id, unix.IPC_RMID, nil); return err }},
	{"sem", 1, 4, 6, func(id int) error {
		_, _, e := unix.Syscall6(unix.SYS_SEMCTL, uintptr(id), 0, unix.IPC_RMID, 0, 0, 0)
		return errnoErr(e)
	}},
	{"msg", 1, 7, 9, func(id int) error {
		_, _, e := unix.Syscall(unix.SYS_MSGCTL, uintptr(id), unix.IPC_RMID, 0)
		return errnoErr(e)
	}},
}

func errnoErr(e syscall.Errno) error {
	if e == 0 {
		return nil
	}
	return e
}

// removeSysVIPC removes the SysV objects uid owns or created.
func removeSysVIPC(uid uint32) []error {
	var errs []error
	want := strconv.FormatUint(uint64(uid), 10)
	for _, k := range sysvKinds {
		for _, id := range sysvOwned(filepath.Join(sysvIPCDir, k.file), k.id, k.uid, k.cuid, want) {
			if err := k.remove(id); err != nil && !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.EIDRM) {
				errs = append(errs, fmt.Errorf("%s %d: %w", k.file, id, err))
			}
		}
	}
	return errs
}

// sysvOwned lists the ids in a /proc/sysvipc table whose owner or
// creator is uid.
func sysvOwned(path string, idCol, uidCol, cuidCol int, uid string) []int {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var ids []int
	sc := bufio.NewScanner(f)
	sc.Scan() // header
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) <= max(idCol, uidCol, cuidCol) {
			continue
		}
		if fields[uidCol] != uid && fields[cuidCol] != uid {
			continue
		}
		if id, err := strconv.Atoi(fields[idCol]); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// removeOwnedUnder removes everything under dir that uid owns: files,
// and directories once emptied, as systemd's clean_posix_shm does.
//
// /dev/shm is world-writable, so the user being cleaned up chose every
// name in it and may have left a symlink where a directory was. The walk
// is therefore by descriptor — openat with O_NOFOLLOW, fstatat without
// following, unlinkat — and never resolves a path a user could have
// swapped under it.
func removeOwnedUnder(dir string, uid uint32) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return err
	}
	return removeOwnedAt(fd, uid, 0)
}

// removeOwnedAt works through the directory open at fd, and closes it.
func removeOwnedAt(fd int, uid uint32, depth int) error {
	d := os.NewFile(uintptr(fd), "")
	defer d.Close()
	if depth > 64 {
		return errors.New("directories nested too deep")
	}
	names, err := d.Readdirnames(-1)
	if err != nil {
		return err
	}
	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil && !errors.Is(err, unix.ENOENT) {
			firstErr = err
		}
	}
	for _, name := range names {
		var st unix.Stat_t
		if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			note(err)
			continue
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			sub, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				note(err)
				continue
			}
			note(removeOwnedAt(sub, uid, depth+1))
			if st.Uid == uid {
				// Fails, rightly, while someone else's file is still in it.
				if err := unix.Unlinkat(fd, name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOTEMPTY) {
					note(err)
				}
			}
			continue
		}
		if st.Uid == uid {
			note(unix.Unlinkat(fd, name, 0))
		}
	}
	return firstErr
}
