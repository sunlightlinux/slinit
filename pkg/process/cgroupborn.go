package process

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"
)

// A child can be born in a cgroup (CLONE_INTO_CGROUP) only where nobody
// but slinit can freeze it. A fork returns when the child has reached its
// exec, and a child in a frozen cgroup never does: PID 1 would wait, with
// the scheduling lock held, for as long as the cgroup's owner liked. A
// look before the fork does not help, as he can freeze it right after.
//
// Where somebody else can, the child is born in slinit's own cgroup and
// waits at the start gate, in slinit-runner, until slinit has moved it. A
// freeze then holds the child and no one else, and SIGKILL still ends it.

// clone3Refused reports whether clone3(2), and so CLONE_INTO_CGROUP, is not
// to be had: Docker's seccomp filter answers ENOSYS in a container without
// CAP_SYS_ADMIN, as Linux before 5.3 does. The kernel's own answer to a call
// without arguments is EINVAL.
var clone3Refused = sync.OnceValue(func() bool {
	_, _, errno := syscall.RawSyscall(unix.SYS_CLONE3, 0, 0, 0)
	return errno != syscall.EINVAL
})

// CgroupProcsEnv names the environment variable that tells slinit-runner
// which descriptor to enter the service's cgroup with, right before its
// exec.
const CgroupProcsEnv = "SLINIT_RUNNER_CGROUP_PROCS_FD"

// runnerEnters reports whether the runner enters the cgroup by itself, last
// of all. Moved at the start gate, as elsewhere, it is a Go program under the
// service's limits: with a cgroup-pids-max of 4 it could not have its threads
// at every other start, and the service failed. One of an earlier version
// would run the service outside the cgroup, so that one is still moved.
func runnerEnters(p ExecParams) bool {
	return p.noCloneInto && !bornOutside(p) && !runnerHasRoom(p) && lookAtRunner(p.RunnerPath).enters
}

// bornOutside reports whether p's child is born in slinit's own cgroup and
// moved into the service's after the fork: the service's user owns the
// delegated cgroup, so he can remove a subgroup of it (the
// delegate-subgroup, .control), make it again as his own and freeze it. A
// cgroup namespace's root is the cgroup the child is born in, which is
// then the delegated cgroup itself (moveAfterFork): only slinit can freeze
// that.
func bornOutside(p ExecParams) bool {
	return p.bornOutside || p.CgroupPath != "" && p.Cloneflags&syscall.CLONE_NEWCGROUP == 0 &&
		p.SpawnCgroupPath() != p.CgroupPath
}

// cgroupNotOurs reports whether the cgroup p configures, or one above it,
// is in somebody else's hands: an explicit cgroup inside one delegated to
// another user. That is so when he can write its cgroup.freeze, or the
// directory it is in, where he can remove it and make his own.
func cgroupNotOurs(p ExecParams) bool {
	root := filepath.Clean(cgroupRoot)
	for dir := filepath.Clean(p.CgroupPath); strings.HasPrefix(dir, root+"/"); dir = filepath.Dir(dir) {
		if othersMayWrite(filepath.Join(dir, "cgroup.freeze")) ||
			filepath.Dir(dir) != root && othersMayWrite(filepath.Dir(dir)) {
			return true
		}
	}
	return false
}

// othersMayWrite reports whether path can be written by anyone but root
// and slinit's own user. One that does not exist cannot.
func othersMayWrite(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return !ok || st.Uid != 0 && st.Uid != pathSelf() || fi.Mode().Perm()&0o022 != 0
}

// hasCgroupFilter reports whether p puts a filter on its cgroup.
func hasCgroupFilter(p ExecParams) bool {
	return p.DevicePolicy != "" && p.DevicePolicy != "auto" || len(p.DeviceAllow) > 0 ||
		len(p.IPAddressAllow) > 0 || len(p.IPAddressDeny) > 0 ||
		len(p.SocketBindAllow) > 0 || len(p.SocketBindDeny) > 0 ||
		len(p.RestrictNetworkInterfaces) > 0 || p.BindNetworkInterface != ""
}
