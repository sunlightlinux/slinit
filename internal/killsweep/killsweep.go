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
