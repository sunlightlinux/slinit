package shutdown

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// procRoot is /proc. For tests.
var procRoot = "/proc"

// isStorageDaemon reports a process that must outlive the sweep: one of
// root's whose argv[0] starts with '@'. That is how a daemon the root
// file system needs (mdmon, iscsid, a FUSE server started in the
// initramfs) asks to be left alone until the machine goes down
// (https://systemd.io/ROOT_STORAGE_DAEMONS). Killed, it took the root
// file system with it: every later write and the final sync waited for a
// device that no longer answered. Anybody can write an '@' into argv[0],
// so it counts only with root's real uid.
func isStorageDaemon(pid int) bool {
	dir := filepath.Join(procRoot, strconv.Itoa(pid))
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

// userProcesses lists the processes but this one and the kernel's, the
// storage daemons apart. Zombies are left out. ok is false when /proc
// cannot be read or does not show this process.
func userProcesses() (pids, daemons []int, ok bool) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, nil, false
	}
	self := getpidFunc()
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if pid == self {
			ok = true
			continue
		}
		stat, err := os.ReadFile(filepath.Join(procRoot, e.Name(), "stat"))
		if err != nil || !statNeedsWait(string(stat)) {
			continue // gone since the listing, or nothing to signal
		}
		if isStorageDaemon(pid) {
			daemons = append(daemons, pid)
		} else {
			pids = append(pids, pid)
		}
	}
	return pids, daemons, ok
}

// signalAll sends sig to every process but this one and the storage
// daemons. Without any of those it is kill(-1), which the kernel does in
// one step. Otherwise the processes are signalled one by one, and /proc
// is read again until it shows none that was not signalled: a process
// can have forked meanwhile.
func signalAll(sig syscall.Signal, logger *logging.Logger) {
	_, daemons, ok := userProcesses()
	if !ok || len(daemons) == 0 {
		if err := killFunc(-1, sig); err != nil && err != syscall.ESRCH {
			// ESRCH means no processes to signal - that's fine
			logger.Debug("kill(-1, %v): %v", sig, err)
		}
		return
	}
	logger.Info("Leaving the storage daemon(s) %v running (argv[0] starts with '@')", daemons)
	signalled := map[int]bool{}
	// The bound is for processes that fork faster than they are killed.
	for range 100 {
		pids, _, _ := userProcesses()
		sent := false
		for _, pid := range pids {
			if signalled[pid] {
				continue
			}
			signalled[pid], sent = true, true
			if err := killFunc(pid, sig); err != nil && err != syscall.ESRCH {
				logger.Debug("kill(%d, %v): %v", pid, sig, err)
			}
		}
		if !sent {
			return
		}
	}
}
