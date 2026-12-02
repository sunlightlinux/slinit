package process

import (
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

// KillGroupMembers SIGKILLs every process whose process group id (or,
// with session, session id) is id: what is left of a service's group
// once its main process is gone, when that main process was adopted
// (MAINPID=) and is not the group's leader, so kill(-pgid) is no longer
// a safe way to reach the group. It returns how many processes it
// killed.
//
// The members are found by reading /proc/*/stat. Each one is then
// opened as a pidfd, its group or session read again with the pidfd
// held, and its being alive confirmed through the pidfd before the
// SIGKILL goes through the pidfd: a process that exited and whose pid
// number was taken by another between the scan and the signal is never
// hit. Members forked during a sweep are caught by the next round; it
// stops after a round that kills nothing, or after maxRounds.
//
// The caller vouches for id: a group or session id names somebody
// else's group only once nothing holds the number, and the service side
// sweeps an id only while a process of its own held it a moment ago.
//
// Unlike KillProcessGroup it reaps no one with wait4(-pgid), which
// would take a child slinit waits for itself (a launched main process
// still running): the killed processes that are slinit's children and
// that nothing else waits for are reaped through their pidfds, briefly;
// PID 1's reaper collects any it misses.
func KillGroupMembers(id int, session bool) int {
	if id <= 1 {
		return 0
	}
	const maxRounds = 4
	self := os.Getpid()
	var reap []*os.File
	killed := 0
	for round := 0; round < maxRounds; round++ {
		n := 0
		for _, pid := range groupMemberPIDs(id, session, self) {
			f, ok := killMember(pid, id, session)
			if !ok {
				continue
			}
			n++
			if f != nil {
				reap = append(reap, f)
			}
		}
		killed += n
		if n == 0 {
			break
		}
	}
	reapKilled(reap)
	return killed
}

// groupMemberPIDs lists the processes /proc shows in group (or session)
// id, other than self and PID 1.
func groupMemberPIDs(id int, session bool, self int) []int {
	d, err := os.Open("/proc")
	if err != nil {
		return nil
	}
	names, _ := d.Readdirnames(-1)
	d.Close()
	var out []int
	for _, name := range names {
		pid, err := strconv.Atoi(name)
		if err != nil || pid <= 1 || pid == self {
			continue
		}
		if _, pg, sid, ok := procStatIDs(pid); ok && matchesGroup(pg, sid, id, session) {
			out = append(out, pid)
		}
	}
	return out
}

func matchesGroup(pg, sid, id int, session bool) bool {
	if session {
		return sid == id
	}
	return pg == id
}

// killMember SIGKILLs pid through a pidfd if it is still, with the
// pidfd held, a running member of the group. ok reports a kill. The
// pidfd is returned for reaping when pid is slinit's child and no
// waiter is registered for it; otherwise it is closed.
func killMember(pid, id int, session bool) (reap *os.File, ok bool) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		return nil, false
	}
	f, err := pidfdFile(fd)
	if err != nil {
		return nil, false
	}
	ppid, pg, sid, statOK := procStatIDs(pid)
	alive, _ := pidfdAlive(f)
	if !statOK || !alive || !matchesGroup(pg, sid, id, session) {
		f.Close()
		return nil, false
	}
	rc, err := f.SyscallConn()
	if err != nil {
		f.Close()
		return nil, false
	}
	var serr error
	if rc.Control(func(fd uintptr) { serr = unix.PidfdSendSignal(int(fd), unix.SIGKILL, nil, 0) }) != nil || serr != nil {
		f.Close()
		return nil, false
	}
	if ppid == os.Getpid() && !DefaultExitRouter.registered(pid) {
		return f, true
	}
	f.Close()
	return nil, true
}

// reapKilled collects the killed children through their pidfds, waiting
// at most reapWait for them to die; each pidfd is closed.
func reapKilled(fs []*os.File) {
	deadline := time.Now().Add(reapWait)
	for _, f := range fs {
		rc, err := f.SyscallConn()
		if err == nil {
			_ = rc.Control(func(fd uintptr) {
				for !pidfdReadable(int(fd)) && time.Now().Before(deadline) {
					time.Sleep(2 * time.Millisecond)
				}
				var si siginfoChild
				_ = waitidPidfd(int(fd), &si, unix.WEXITED|unix.WNOHANG)
			})
		}
		f.Close()
	}
}

// reapWait bounds reapKilled; a SIGKILLed process is gone in well under
// this.
const reapWait = 200 * time.Millisecond

// registered reports whether a waiter is registered for pid.
func (r *ExitRouter) registered(pid int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.m[pid]
	return ok
}
