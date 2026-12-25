// Package killsweep signals every process but init and the storage daemons
// of the root file system: before the machine goes down, and before
// switch-root leaves the initramfs.
package killsweep

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// Sweep is what a sweep works on. Kill is asked for -1, as kill(2) is.
type Sweep struct {
	Proc string // where proc is mounted
	Self int    // this process, never signalled one by one
	Kill func(pid int, sig syscall.Signal) error
}

// isStorageDaemon reports a process that must outlive the sweep: one of
// root's whose argv[0] starts with '@'. That is how a daemon the root
// file system needs (mdmon, iscsid, a FUSE server started in the
// initramfs) asks to be left alone until the machine goes down
// (https://systemd.io/ROOT_STORAGE_DAEMONS). Killed, it took the root
// file system with it: every later write and the final sync waited for a
// device that no longer answered. Anybody can write an '@' into argv[0],
// so it counts only with root's real uid.
func (s Sweep) isStorageDaemon(pid int) bool {
	dir := filepath.Join(s.Proc, strconv.Itoa(pid))
	f, err := os.Open(filepath.Join(dir, "cmdline"))
	if err != nil {
		return false
	}
	var first [1]byte
	n, _ := f.Read(first[:])
	f.Close()
	if n != 1 || first[0] != '@' {
		return false
	}
	status, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(status), "\n") {
		if rest, ok := strings.CutPrefix(line, "Uid:"); ok {
			uids := strings.Fields(rest)
			return len(uids) > 0 && uids[0] == "0"
		}
	}
	return false
}

// Processes lists the processes but this one and the kernel's, the
// storage daemons apart. Zombies are left out. ok is false when /proc
// cannot be read or does not show this process.
func (s Sweep) Processes() (pids, daemons []int, ok bool) {
	entries, err := os.ReadDir(s.Proc)
	if err != nil {
		return nil, nil, false
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if pid == s.Self {
			ok = true
			continue
		}
		stat, err := os.ReadFile(filepath.Join(s.Proc, e.Name(), "stat"))
		if err != nil || !statNeedsWait(string(stat)) {
			continue // gone since the listing, or nothing to signal
		}
		if s.isStorageDaemon(pid) {
			daemons = append(daemons, pid)
		} else {
			pids = append(pids, pid)
		}
	}
	return pids, daemons, ok
}

// Signal sends sig to every process but this one and the storage
// daemons. Without any of those it is kill(-1), which the kernel does in
// one step. Otherwise the processes are signalled one by one, and /proc
// is read again until it shows none that was not signalled: a process
// can have forked meanwhile.
func (s Sweep) Signal(sig syscall.Signal, logger *logging.Logger) {
	_, daemons, ok := s.Processes()
	if !ok || len(daemons) == 0 {
		if err := s.Kill(-1, sig); err != nil && err != syscall.ESRCH {
			// ESRCH means no processes to signal - that's fine
			logger.Debug("kill(-1, %v): %v", sig, err)
		}
		return
	}
	logger.Info("Leaving the storage daemon(s) %v running (argv[0] starts with '@')", daemons)
	signalled := map[int]bool{}
	// The bound is for processes that fork faster than they are killed.
	for range 100 {
		pids, _, _ := s.Processes()
		sent := false
		for _, pid := range pids {
			if signalled[pid] {
				continue
			}
			signalled[pid], sent = true, true
			if err := s.Kill(pid, sig); err != nil && err != syscall.ESRCH {
				logger.Debug("kill(%d, %v): %v", pid, sig, err)
			}
		}
		if !sent {
			return
		}
	}
}

// Wake sends SIGCONT to all that Signal does, right after a SIGTERM: a
// stopped process (Ctrl-Z) acts on a signal only once it runs again.
func (s Sweep) Wake(logger *logging.Logger) {
	pids, daemons, ok := s.Processes()
	if !ok {
		return
	}
	if len(daemons) == 0 {
		pids = []int{-1}
	}
	for _, pid := range pids {
		s.send(pid, syscall.SIGCONT, logger)
	}
}

// Started returns a test for a process that is not there now. Called before
// the SIGTERM, it tells what a process started to act on that.
func (s Sweep) Started() func(pid int) bool {
	pids, _, ok := s.Processes()
	before := make(map[int]bool, len(pids))
	for _, pid := range pids {
		before[pid] = true
	}
	return func(pid int) bool { return ok && !before[pid] }
}

// Saving reports whether a process on a terminal is left that has the
// SIGTERM to act on, or was started by one that had. It is not yet time for
// HangUp then: a shell that leaves hangs up what was started from it, and the
// kernel hangs up the foreground processes of a session whose leader has gone,
// so a program that was saving its work ended there.
func (s Sweep) Saving(started func(pid int) bool) bool {
	pids, _, _ := s.Processes()
	for _, pid := range pids {
		if s.hasTerminal(pid) && (started(pid) || s.signals(pid).handlesTerm()) {
			return true
		}
	}
	return false
}

// HangUp sends SIGHUP to each process that has a terminal, as systemd's
// shutdown does: an interactive shell ignores SIGTERM and leaves, its
// history written, when the terminal goes. Other than systemd's, it
// spares what Saving waits for, if it would die of the SIGHUP.
func (s Sweep) HangUp(started func(pid int) bool, logger *logging.Logger) {
	pids, _, _ := s.Processes()
	for _, pid := range pids {
		if m := s.signals(pid); s.hasTerminal(pid) && !((started(pid) || m.handlesTerm()) && m.diesOfHangup()) {
			s.send(pid, syscall.SIGHUP, logger)
		}
	}
}

// HangUpAgain is for who has missed the SIGHUP of HangUp some time ago, and
// only for them: a second one ends a shell that is still writing its history
// or runs its EXIT trap. A shell can miss it that got it as its foreground
// job had ended and before it read the next line (bash 5.2): it reads on. So
// that is what is looked for: a process on a terminal that ignores SIGTERM,
// as an interactive shell does, has a handler for SIGHUP, and waits for
// input.
func (s Sweep) HangUpAgain(logger *logging.Logger) {
	pids, _, _ := s.Processes()
	for _, pid := range pids {
		m := s.signals(pid)
		if inMask(m.ignored, syscall.SIGTERM) && inMask(m.caught, syscall.SIGHUP) && s.hasTerminal(pid) && s.waitsForInput(pid) {
			s.send(pid, syscall.SIGHUP, logger)
		}
	}
}

// waitsForInput reports whether the process sleeps in poll, select or a read
// from a terminal, and not in a wait for a child or for a disk or server. A
// kernel that does not say where answers no.
func (s Sweep) waitsForInput(pid int) bool {
	wchan, err := os.ReadFile(filepath.Join(s.Proc, strconv.Itoa(pid), "wchan"))
	if err != nil {
		return false
	}
	// The compiler may add a suffix: poll_schedule_timeout.constprop.0.
	name, _, _ := strings.Cut(strings.TrimSpace(string(wchan)), ".")
	switch name {
	case "poll_schedule_timeout", "do_poll", "do_sys_poll", "do_select", "core_sys_select", "wait_woken", "n_tty_read":
		return true
	}
	return false
}

// send is Kill with a failure logged; a process that is gone is none.
func (s Sweep) send(pid int, sig syscall.Signal, logger *logging.Logger) {
	if err := s.Kill(pid, sig); err != nil && err != syscall.ESRCH {
		logger.Debug("kill(%d, %v): %v", pid, sig, err)
	}
}

// hasTerminal reports whether the process has a controlling terminal.
func (s Sweep) hasTerminal(pid int) bool {
	stat, err := os.ReadFile(filepath.Join(s.Proc, strconv.Itoa(pid), "stat"))
	return err == nil && statHasTerminal(string(stat))
}

// statHasTerminal reads the controlling terminal, the fifth field after the
// name, from a /proc/PID/stat line.
func statHasTerminal(stat string) bool {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return false
	}
	f := strings.Fields(stat[i+1:])
	return len(f) >= 5 && f[4] != "0"
}

// signalMasks are the signal sets of a process, from /proc/PID/status.
type signalMasks struct{ pending, blocked, ignored, caught uint64 }

// signals reads them. What cannot be read is empty.
func (s Sweep) signals(pid int) (m signalMasks) {
	status, _ := os.ReadFile(filepath.Join(s.Proc, strconv.Itoa(pid), "status"))
	for _, line := range strings.Split(string(status), "\n") {
		name, value, _ := strings.Cut(line, ":")
		var mask *uint64
		switch name {
		case "SigPnd", "ShdPnd":
			mask = &m.pending
		case "SigBlk":
			mask = &m.blocked
		case "SigIgn":
			mask = &m.ignored
		case "SigCgt":
			mask = &m.caught
		default:
			continue
		}
		if bits, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64); err == nil {
			*mask |= bits
		}
	}
	return m
}

func inMask(mask uint64, sig syscall.Signal) bool { return mask&(1<<(uint(sig)-1)) != 0 }

// handlesTerm reports a process that was sent a SIGTERM and has a handler
// for it, or has it blocked to wait for it (sigwait, signalfd). The kernel
// shows the signal as not blocked during a sigwait, but as pending until
// the process has it, and as blocked again from then on.
func (m signalMasks) handlesTerm() bool {
	return inMask(m.caught|m.blocked|m.pending, syscall.SIGTERM)
}

// diesOfHangup reports a process that has SIGHUP at its default.
func (m signalMasks) diesOfHangup() bool {
	return !inMask(m.caught|m.blocked|m.ignored, syscall.SIGHUP)
}

// pfKthread is the kernel's PF_KTHREAD, in the flags field of /proc/PID/stat.
const pfKthread = 0x00200000

// statNeedsWait reads a /proc/PID/stat line. A kernel thread ignores signals
// and a zombie has nothing left to finish, so neither is worth waiting for. The
// name in parentheses may hold spaces and parentheses, hence the last one. A
// line that cannot be parsed counts as a process.
func statNeedsWait(stat string) bool {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return true
	}
	f := strings.Fields(stat[i+1:])
	if len(f) < 7 {
		return true
	}
	if f[0] == "Z" || f[0] == "X" {
		return false
	}
	flags, err := strconv.ParseUint(f[6], 10, 64)
	return err != nil || flags&pfKthread == 0
}
