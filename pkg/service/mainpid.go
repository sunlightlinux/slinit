package service

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
	"golang.org/x/sys/unix"
)

// sd_notify MAINPID=: a service names another of its processes as its
// main process, as systemd's service_notify_message does. The usual case
// is a launcher that forks the daemon, reports the daemon's pid, and
// exits: without MAINPID= slinit would take the launcher's exit for the
// service's.
//
// What is accepted, and why. The process named is the one slinit will
// signal to stop and reload the service, and whose exit it acts on, so
// a service must not be able to point slinit at a process that is not
// its own — `MAINPID=<sshd's pid>` and then a stop would be a way to
// kill sshd. The new main process must
//
//   - not be PID 1, or slinit itself;
//   - be a running process (not a zombie, not a thread id), held by a
//     pidfd from before it is judged to the end, so the judging and the
//     supervision that follows are about one process and never about
//     another that inherited its number;
//   - not be a process slinit started itself and is waiting for (a
//     hook, another service's main process): it is registered with the
//     exit router, and stays its owner's. The run's own launched
//     process, still running, is the exception: naming it hands the
//     main process back to it;
//   - belong to the service: in a service with a cgroup of its own, be
//     in that cgroup (or below it), which is systemd's rule; otherwise
//     be a descendant of the current main process, or a member of the
//     process group or session slinit created when it launched the run.
//     Without a cgroup slinit has no other record of what the service
//     forked, and a process cannot enter another's process group or
//     session except by being forked into it or by choosing to join it.
//
// systemd also accepts a process outside the service when root sent the
// message. slinit does not: most services run as root, and that would
// leave the rule above with no force.
//
// The message itself must pass notify-access, as every message does:
// from the main process, or, unless notify-access = main, from one of
// its descendants. The process group rule is not extended to senders:
// see notifySenderAllowed. It is acted on while the service
// is starting or started, and not during a stop or a state hook, whose
// bookkeeping is keyed to the process it began with.
//
// A refusal is logged, once per pid named, with the sender.

// mainAdoption is the main process a service named with MAINPID=, for
// the run whose launched process exits on launchCh.
type mainAdoption struct {
	proc     *process.AdoptedProcess
	launchCh <-chan process.ChildExit
}

// noteLaunchLocked records the process launched for a new run. Caller
// holds queueMu.
func (s *ProcessService) noteLaunchLocked(pid int, exitCh <-chan process.ChildExit) {
	s.clearAdoptionLocked()
	s.launchPID = pid
	s.launchExitCh = exitCh
	s.launchGone.Store(false)
	s.launchGroup.Store(int64(pid))
	s.lastRejectedMainPID = 0
	s.mainExitSeen = false
}

// clearAdoptionLocked drops an adoption, when its process has exited or
// the run is over. Caller holds queueMu.
func (s *ProcessService) clearAdoptionLocked() {
	s.releaseAdoptionLocked()
	s.launchGroup.Store(0)
}

// releaseAdoptionLocked stops following an adopted process. Caller
// holds queueMu.
func (s *ProcessService) releaseAdoptionLocked() {
	if a := s.adoption.Swap(nil); a != nil {
		a.proc.Release()
	}
}

// launcherPID is the process slinit launched for the run while it is still
// there and MAINPID= has named another main process, else 0. Read without
// queueMu.
func (s *ProcessService) launcherPID() int {
	if s.adoption.Load() == nil || s.launchGone.Load() {
		return 0
	}
	return int(s.launchGroup.Load())
}

// setMainPIDLocked makes pid the main process and wakes the monitor to
// watch it. Caller holds queueMu.
func (s *ProcessService) setMainPIDLocked(pid, sender int) {
	prev := s.pid
	s.pid = pid
	s.pidPublished.Store(int64(pid))
	s.lastRejectedMainPID = 0
	s.services.logger.Info("Service '%s': main process is now %d (was %d), from MAINPID= sent by pid %d",
		s.serviceName, pid, prev, sender)
	if s.timerUpdateCh != nil {
		select {
		case s.timerUpdateCh <- struct{}{}:
		default:
		}
	}
}

// mainPIDRefusalBurst refusals within mainPIDRefusalWindow end the
// handling of MAINPID= for the rest of that window.
const (
	mainPIDRefusalBurst  = 10
	mainPIDRefusalWindow = 10 * time.Second
)

// notifiedMainPID is the process msg names as the main one, -1 for none,
// and a check that the process with that pid is the one meant: the pid may
// have passed to another by the time slinit reads the message. MAINPIDFD=1
// brings a pidfd, and goes before MAINPID= as in systemd; MAINPIDFDID= is
// the inode id of one, and counts where the kernel has them. The check is
// for a process held by a pidfd (process.AdoptProcess); with pid -1 it says
// why there is none.
func notifiedMainPID(msg process.NotifyMessage, fds []*os.File) (pid int, same func(pid int) error) {
	switch {
	case msg.MainPIDFD:
		if len(fds) != 1 {
			return -1, func(int) error {
				return fmt.Errorf("MAINPIDFD=1 came with %d descriptors, want one", len(fds))
			}
		}
		f := fds[0]
		if pid = process.PidfdPid(f); pid == 0 {
			return -1, func(int) error { return errors.New("the descriptor is not the pidfd of a running process") }
		}
		return pid, func(pid int) error {
			if process.PidfdPid(f) != pid {
				return errors.New("the process of the pidfd has ended")
			}
			return nil
		}
	case msg.HasMainPIDFDID && msg.MainPID > 0:
		return msg.MainPID, func(pid int) error {
			if msg.MainPIDFDID == 0 {
				return errors.New("MAINPIDFDID= is not a number")
			}
			if id, ok := process.PidfdID(pid); ok && id != msg.MainPIDFDID {
				return fmt.Errorf("the pid is another process's now (pidfd id %d, MAINPIDFDID=%d)", id, msg.MainPIDFDID)
			}
			return nil
		}
	}
	return msg.MainPID, nil
}

// adoptMainPID is MAINPID=, from sender, a sender notify-access allows.
// pid is -1 when the value was not a pid; same, if any, says whether the
// process is the one that was meant (notifiedMainPID).
func (s *ProcessService) adoptMainPID(pid, sender int, same func(pid int) error) {
	if !s.lockForNotify() {
		return // the listener is being stopped under queueMu
	}
	defer s.services.queueMu.Unlock()
	// A sender that keeps naming pids that are refused (MAINPID=2, 3, 4
	// ...) made PID 1 walk /proc under queueMu, and log, for each
	// datagram. Past a burst of refusals in a window, the rest of the
	// window is ignored, said once.
	now := time.Now()
	if now.Sub(s.mainPIDWindow) > mainPIDRefusalWindow {
		s.mainPIDWindow, s.mainPIDRefused = now, 0
	}
	if s.mainPIDRefused >= mainPIDRefusalBurst {
		return
	}
	err := s.adoptMainPIDLocked(pid, sender, same)
	if err == nil {
		return
	}
	if s.mainPIDRefused++; s.mainPIDRefused == mainPIDRefusalBurst {
		s.services.logger.Error("Service '%s': %d MAINPID= refused within %v; ignoring MAINPID= for the rest of it",
			s.serviceName, mainPIDRefusalBurst, mainPIDRefusalWindow)
		return
	}
	if pid == s.lastRejectedMainPID {
		return
	}
	s.lastRejectedMainPID = pid
	if pid < 0 && same != nil {
		s.services.logger.Error("Service '%s': MAINPIDFD=1 from pid %d refused: %v",
			s.serviceName, sender, err)
		return
	}
	if pid < 0 {
		s.services.logger.Error("Service '%s': MAINPID= from pid %d is not a pid, ignoring",
			s.serviceName, sender)
		return
	}
	s.services.logger.Error("Service '%s': MAINPID=%d from pid %d refused: %v",
		s.serviceName, pid, sender, err)
}

// adoptMainPIDLocked makes pid the main process if the rules above
// allow it. Caller holds queueMu.
func (s *ProcessService) adoptMainPIDLocked(pid, sender int, same func(pid int) error) error {
	if pid <= 0 {
		if same != nil {
			return same(pid)
		}
		return errors.New("not a pid")
	}
	if pid == s.pid {
		return nil // already the main process
	}
	switch st := s.state.Load(); {
	case st != StateStarting && st != StateStarted:
		return fmt.Errorf("the service is %s", st)
	case s.pid <= 0 || s.launchExitCh == nil || s.waitingForDeps || s.mainExitSeen:
		return errors.New("the service has no main process")
	case s.stateHook.Load() != nil:
		return errors.New("a hook of the service is running")
	case s.stopPID > 0:
		return errors.New("the service's stop-command is running")
	}
	if pid == 1 || pid == os.Getpid() {
		return errors.New("it is the service manager")
	}
	if pid == s.launchPID && !s.launchGone.Load() {
		if same != nil {
			if err := same(pid); err != nil {
				return err
			}
		}
		// Back to the process slinit launched, which it still waits
		// for itself.
		s.releaseAdoptionLocked()
		s.setMainPIDLocked(pid, sender)
		return nil
	}

	cgroup := s.OwnCgroupPath()
	main := s.pid
	check := func(p int) error {
		if same != nil {
			if err := same(p); err != nil {
				return err
			}
		}
		if cgroup != "" {
			if !pidInCgroup(p, cgroup) {
				return fmt.Errorf("it is not in the service's cgroup %s", cgroup)
			}
			return nil
		}
		if isDescendantOf(p, main) || s.inLaunchGroup(p) {
			return nil
		}
		return fmt.Errorf("it is not a process of the service (not a descendant of main process %d, nor in the process group or session of the run)", main)
	}
	a, err := process.AdoptProcess(pid, check)
	switch {
	case err == nil:
	case errors.Is(err, process.ErrNotAlive):
		return errors.New("no such running process")
	case errors.Is(err, process.ErrManagedChild):
		return errors.New("it is a process slinit started itself")
	case errors.Is(err, unix.EINVAL):
		return errors.New("not a process id (a thread's?)")
	default:
		return err
	}

	if old := s.adoption.Swap(&mainAdoption{proc: a, launchCh: s.launchExitCh}); old != nil {
		old.proc.Release()
	}
	s.setMainPIDLocked(pid, sender)
	return nil
}

// launchExitSuperseded handles the exit of the launched process once the
// service has named another main process: noted, not acted on. Reports
// false when the exit is the service's to handle.
func (s *ProcessService) launchExitSuperseded(exit process.ChildExit) bool {
	s.services.queueMu.Lock()
	defer s.services.queueMu.Unlock()
	a := s.adoption.Load()
	if a == nil || exit.PID != s.launchPID || exit.PID == s.pid {
		// The service's exit: no MAINPID= from now on changes that.
		s.mainExitSeen = true
		return false
	}
	s.launchGone.Store(true)
	s.services.logger.Info("Service '%s': launched process %d exited (%s); the main process is %d (MAINPID=)",
		s.serviceName, exit.PID, exitDetail(exit), s.pid)
	return true
}

// adoptedExitCurrent reports whether the exit of an adopted process is
// the service's: false when a later MAINPID= replaced that process
// before its exit was taken. Then no MAINPID= changes it any more.
func (s *ProcessService) adoptedExitCurrent(exit process.ChildExit) bool {
	s.services.queueMu.Lock()
	defer s.services.queueMu.Unlock()
	if exit.PID != s.pid {
		return false
	}
	s.mainExitSeen = true
	return true
}

// syncNotifyBeforeExit waits, briefly, for the notify listener to handle
// every message queued before the launched process's exit was seen, so a
// MAINPID= sent just before the exit is acted on before the exit is: the
// sender's datagram is in the socket before its exit is. Only while the
// service is starting or started, the states MAINPID= is taken in.
func (s *ProcessService) syncNotifyBeforeExit() {
	s.services.queueMu.RLock()
	l := s.notifySock
	st := s.state.Load()
	s.services.queueMu.RUnlock()
	if l == nil || (st != StateStarting && st != StateStarted) {
		return
	}
	l.Sync(notifySyncTimeout)
}

// notifySyncTimeout bounds syncNotifyBeforeExit: the listener normally
// answers in microseconds, and an exit is not held up longer than this
// if it does not.
const notifySyncTimeout = 500 * time.Millisecond

// inLaunchGroup reports whether pid is in the process group or session
// slinit created when it launched this run (the launched process is
// their leader, so both ids are its pid). It qualifies a MAINPID=
// target, not a sender (see notifySenderAllowed). Uses no lock fields.
//
// Group and session ids are pid numbers, and one can name somebody
// else's group only once nothing holds the number. While the launched
// process has not exited, it holds it. After that, the current main
// process holds it if it is in the group or session itself, and that is
// checked, with the main process confirmed alive through its pidfd after
// its ids were read.
func (s *ProcessService) inLaunchGroup(pid int) bool {
	lp := int(s.launchGroup.Load())
	if lp <= 0 || pid <= 0 {
		return false
	}
	pg, sid, ok := procPgrpSession(pid)
	if !ok || (pg != lp && sid != lp) {
		return false
	}
	if !s.launchGone.Load() {
		return true
	}
	a := s.adoption.Load()
	if a == nil {
		return false
	}
	mpg, msid, ok := procPgrpSession(a.proc.PID())
	return ok && (mpg == lp || msid == lp) && a.proc.Alive()
}

// isDescendantOf reports whether pid descends from ancestor, read from
// /proc at most 64 generations up. A process re-parented away from its
// ancestor (a double fork, or the ancestor's exit) no longer does.
func isDescendantOf(pid, ancestor int) bool {
	if ancestor <= 0 {
		return false
	}
	for i := 0; i < 64 && pid > 1; i++ {
		pid = parentPID(pid)
		if pid == ancestor {
			return true
		}
	}
	return false
}

// procPgrpSession is pid's process group and session from
// /proc/PID/stat; ok false when it cannot be read.
func procPgrpSession(pid int) (pgrp, session int, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, false
	}
	// state ppid pgrp session ...
	f := bytes.Fields(b[i+1:])
	if len(f) < 4 {
		return 0, 0, false
	}
	pg, err1 := strconv.Atoi(string(f[2]))
	sid, err2 := strconv.Atoi(string(f[3]))
	return pg, sid, err1 == nil && err2 == nil
}

// mainSignalTarget is what a signal for the main process goes to,
// captured under queueMu for a sender that signals after letting it go.
type mainSignalTarget struct {
	pid         int
	adopted     *process.AdoptedProcess
	launchGroup int
}

// mainTarget captures the main process for signalling. Caller holds
// queueMu.
func (s *ProcessService) mainTarget() mainSignalTarget {
	t := mainSignalTarget{pid: s.pid}
	if a := s.adoption.Load(); a != nil && a.proc.PID() == s.pid {
		t.adopted, t.launchGroup = a.proc, s.launchPID
	}
	return t
}

// signalMain sends sig to the main process, and to its process group
// unless processOnly. Caller holds queueMu.
func (s *ProcessService) signalMain(sig syscall.Signal, processOnly bool) error {
	return s.mainTarget().signal(sig, processOnly)
}

// signal is SignalProcess for the launched process, whose pid is its
// process group's id. An adopted one is signalled through its pidfd;
// its group is signalled too unless processOnly, when the group is its
// own (it leads it) or the one slinit created for the run, and the
// process was alive, so still in that group, after its group id was
// read. Any other group is not the service's to signal.
func (t mainSignalTarget) signal(sig syscall.Signal, processOnly bool) error {
	if t.adopted == nil {
		return process.SignalProcess(t.pid, sig, processOnly)
	}
	if !processOnly {
		if pg, _, ok := procPgrpSession(t.pid); ok && (pg == t.pid || (t.launchGroup > 0 && pg == t.launchGroup)) &&
			t.adopted.Alive() {
			return syscall.Kill(-pg, sig)
		}
	}
	return t.adopted.Signal(sig)
}

// groupSweep is a process group, or with session a session, to SIGKILL
// what is left of after an adopted main process's exit.
type groupSweep struct {
	id      int
	session bool
}

// adoptedExitSweep picks the groups and sessions left behind by an
// adopted main process's exit that are the service's to end, as a
// launched main process's group is ended with it (KillProcessGroup):
// the group and session slinit created for the launched process, and
// the adopted process's own, if it led one.
//
// An id is taken only while something of the service still held it a
// moment ago, so it cannot have been reused by a stranger's group: the
// launched process, if it has not exited; otherwise the adopted process
// itself, whose group and session were read while it was an unreaped
// zombie (exit.Pgrp, exit.Sid), or, when PID 1's reaper took it before
// that read, when it was last seen alive: a number then freed and
// reused within that moment is the one case this cannot rule out, as
// KillProcessGroup's kill(-pid) after a reap cannot. Each member is
// then checked and killed
// through a pidfd (process.KillGroupMembers). A group the adopted
// process joined that is neither is not the service's, and is left.
func adoptedExitSweep(exit process.ChildExit, launchPID int, launchGone bool) []groupSweep {
	var out []groupSweep
	add := func(id int, session bool) {
		if id <= 1 {
			return
		}
		for _, g := range out {
			if g.id == id && g.session == session {
				return
			}
		}
		out = append(out, groupSweep{id, session})
	}
	if !launchGone {
		add(launchPID, false)
		add(launchPID, true)
	}
	for _, own := range []int{launchPID, exit.PID} {
		if exit.Pgrp == own {
			add(own, false)
		}
		if exit.Sid == own {
			add(own, true)
		}
	}
	return out
}
