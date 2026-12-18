package main

import (
	"fmt"
	"os"
	"slices"

	"github.com/sunlightlinux/slinit/internal/ipcclean"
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
// reported and skipped.
func removeIPC(uid uint32) {
	for _, e := range ipcclean.RemoveUID(uid, 0) {
		fmt.Fprintf(os.Stderr, "slinit-logind: RemoveIPC uid %d: %v\n", uid, e)
	}
}
