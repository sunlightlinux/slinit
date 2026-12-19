package shutdown

import (
	"bufio"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
	"golang.org/x/sys/unix"
)

// mountEntry represents a single row parsed from /proc/mounts.
type mountEntry struct {
	source string
	target string
	fstype string
	opts   string
}

// unmountProcPath and swapsProcPath are overridable for tests.
var (
	unmountProcPath = "/proc/mounts"
	swapsProcPath   = "/proc/swaps"
)

// mockable syscalls for umount/swapoff tests.
var (
	unmountFunc = syscall.Unmount
	mountFunc   = unix.Mount
	swapoffFunc = swapoffSyscall
)

// swapoffSyscall invokes swapoff(2) directly. golang.org/x/sys/unix does
// not wrap this syscall on Linux, so we call it through SYS_SWAPOFF.
func swapoffSyscall(path string) error {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return err
	}
	_, _, errno := syscall.Syscall(unix.SYS_SWAPOFF, uintptr(unsafe.Pointer(p)), 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}

// readMounts parses /proc/mounts (or a compatible file) and returns its
// entries in the order they appear.
func readMounts(path string) ([]mountEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseMounts(f)
}

// parseMounts has no line limit: an overlay with many lower layers makes
// a line longer than bufio.Scanner takes, and a table that cannot be read
// is a shutdown with nothing unmounted. On a read error it returns what
// it parsed up to there along with the error. A line the read ended in
// the middle of is not an entry: cut inside the type, "nfs4" would read
// as some local "nf", and cut inside the path it names another place.
// The kernel ends every line of the table with a newline.
func parseMounts(r io.Reader) ([]mountEntry, error) {
	var entries []mountEntry
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadString('\n')
		fields := strings.Fields(line)
		if len(fields) >= 3 && strings.HasSuffix(line, "\n") {
			e := mountEntry{
				source: unescapeMount(fields[0]),
				target: unescapeMount(fields[1]),
				fstype: fields[2],
			}
			if len(fields) >= 4 {
				e.opts = fields[3]
			}
			entries = append(entries, e)
		}
		if err == io.EOF {
			return entries, nil
		}
		if err != nil {
			return entries, err
		}
	}
}

// unescapeMount decodes \NNN octal escapes used by the kernel when writing
// paths to /proc/mounts (e.g. \040 for space, \011 for tab).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			v := 0
			ok := true
			for j := 1; j <= 3; j++ {
				c := s[i+j]
				if c < '0' || c > '7' {
					ok = false
					break
				}
				v = v*8 + int(c-'0')
			}
			if ok {
				sb.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		sb.WriteByte(s[i])
	}
	return sb.String()
}

// sortMountsReverse orders entries so that children unmount before their
// parents. Deeper paths come first; ties are broken lexicographically.
// Mounts stacked on one path keep the reverse of the table's order: the
// later entry is the one on top, the one umount(path) acts on, and it
// has to be met with its own type - an NFS mounted over a local file
// system was unmounted by the rules for the local one underneath.
func sortMountsReverse(entries []mountEntry) {
	slices.Reverse(entries)
	sort.SliceStable(entries, func(i, j int) bool {
		li, lj := len(entries[i].target), len(entries[j].target)
		if li != lj {
			return li > lj
		}
		return entries[i].target > entries[j].target
	})
}

// shouldSkipUnmount returns true for mount points that must remain
// mounted during shutdown, the ones systemd's shutdown keeps:
//
//   - / and /usr, which we run from. They are remounted read-only as the
//     final step so journals don't need replay on the next boot. A busy
//     /usr was detached lazily instead, never read-only.
//   - /proc, /sys, /dev and /run, and what is mounted below the first
//     three. Nothing in them needs writing back, and what follows the
//     unmount pass still uses them: the final sync reads /proc/meminfo
//     to tell a slow sync from a hung one.
func shouldSkipUnmount(e mountEntry) bool {
	switch e.target {
	case "/", "/usr", "/proc", "/sys", "/dev", "/run":
		return true
	}
	for _, api := range []string{"/proc/", "/sys/", "/dev/"} {
		if strings.HasPrefix(e.target, api) {
			return true
		}
	}
	return false
}

// inContainerFunc reports whether this PID 1 is a container's, started
// without the container option (with it, Execute is not reached).
// The probe reads PID 1's environment and /proc/1/cgroup, so unmountAll
// asks before it unmounts anything.
var inContainerFunc = func() bool { return service.DetectContainer() != "" }

// unmountAll unmounts what is in /proc/mounts, deepest first, except for
// what shouldSkipUnmount keeps, disables swap and detaches the loop
// devices, and remounts /usr, when it is a mount of its own, and /
// read-only. Replaces the previous exec of /bin/umount -a -r.
//
// One file system can keep another busy without being mounted below it:
// the image of a loop device is a file on some other mount, a mount can
// hide an earlier one under the same path. So, as systemd's shutdown
// does, it goes round again for what is left as long as a round got
// somewhere. Only what is busy then is detached in use (MNT_DETACH), and
// remounted read-only where that fails.
//
// Swap is disabled after the first round, when the tmpfs mounts are
// gone: their pages in swap would otherwise be read back into memory
// only to be thrown away, and where they do not fit the kernel, with no
// process left to kill, panics ("System is deadlocked on memory").
func unmountAll(logger *logging.Logger) {
	logger.Info("Unmounting filesystems...")

	inContainer := inContainerFunc()

	// The type of what is on top at / and /usr: the first met, in this
	// order. A network filesystem is left as it is: there is no journal
	// to keep clean, and the remount can wait on a server the stopped
	// network no longer reaches (systemd skips it for the same reason).
	finalType := map[string]string{}
	timedOut := map[string]bool{} // given up, not to be waited for again
	var busy []mountEntry
	swapDone := false
	for last, freed := 0, false; ; {
		// Whatever was read is unmounted, and / is remounted read-only
		// even when nothing was: an unreadable table must not leave it
		// writable.
		entries, err := readMounts(unmountProcPath)
		if err != nil {
			logger.Error("Cannot read %s: %v", unmountProcPath, err)
			if last > 0 {
				break // what the round before left busy is still to detach
			}
		}
		sortMountsReverse(entries)

		var todo []mountEntry
		for _, e := range entries {
			if shouldSkipUnmount(e) {
				if _, seen := finalType[e.target]; !seen {
					finalType[e.target] = e.fstype
				}
			} else if !timedOut[e.target] {
				todo = append(todo, e)
			}
		}
		// Not one mount fewer than in the round before, and nothing let
		// go of one: another round would end the same.
		if last > 0 && len(todo) >= last && !freed {
			break
		}
		last = len(todo)

		busy = nil
		hidden, progress := false, false
		blocked := map[string]bool{}
		for _, e := range todo {
			if blocked[e.target] {
				busy = append(busy, e) // under a busy mount on the same path
				continue
			}
			switch unmountBounded(e, logger) {
			case unmountDone:
				progress = true
			case unmountGone:
				hidden = true
			case unmountTimedOut:
				timedOut[e.target] = true
			case unmountBusy:
				blocked[e.target] = true
				busy = append(busy, e)
			}
		}

		freed = false
		if !swapDone {
			freed = swapOff(logger)
			swapDone = true
		}
		// In every round, the first included: a loop device whose image
		// is on / keeps / from going read-only, mounted or not.
		if detachLoops(logger) {
			freed = true
		}
		if len(busy) == 0 && !hidden || !progress && !freed {
			break
		}
	}

	detached := false
	for _, e := range busy {
		// Something in use was taken off this one since, or off the
		// same path: it may come off cleanly now.
		detached = detachBounded(e, detached, logger) || detached
	}
	if detached {
		detachLoops(logger)
	}

	// Final step: remount /usr and / read-only so a dirty shutdown
	// doesn't force fsck on next boot. Not in a container: the remount
	// is the superblock's, and a superblock shared with the host would
	// go read-only for the host too. systemd's shutdown does not remount
	// in a container either.
	if inContainer {
		logger.Debug("In a container: / is not remounted read-only")
		return
	}
	if fstype, mounted := finalType["/usr"]; mounted && !isNetworkFS(fstype) {
		remountReadOnlyBounded("/usr", logger)
	}
	if !isNetworkFS(finalType["/"]) {
		remountReadOnlyBounded("/", logger)
	}
}

// remountReadOnlyBounded remounts target read-only, waiting at most
// umountTimeout: a file system on a device the stopped network carried
// (iSCSI, nbd) blocks in mount(2) like any network file system, and this
// is PID 1 on the last steps before the reboot syscall. Past the limit
// the call is left behind and the shutdown goes on.
func remountReadOnlyBounded(target string, logger *logging.Logger) {
	done := make(chan error, 1)
	mount := mountFunc
	go func() { done <- mount("", target, "", unix.MS_REMOUNT|unix.MS_RDONLY, "") }()
	select {
	case err := <-done:
		if err != nil {
			logger.Debug("remount %s ro: %v", target, err)
		} else {
			logger.Debug("%s remounted read-only", target)
		}
	case <-time.After(umountTimeout):
		logger.Error("Remounting %s read-only timed out after %v, going on without it", target, umountTimeout)
	}
}

// umountTimeout bounds one mount's unmount, as systemd's shutdown bounds
// each umount2 with DEFAULT_TIMEOUT_USEC.
var umountTimeout = 90 * time.Second

// unmountState is what became of one mount.
type unmountState int

const (
	unmountDone     unmountState = iota
	unmountBusy                  // in use, still mounted
	unmountGone                  // no mount at the path: raced, or hidden under a later one
	unmountTimedOut              // given up
)

// unmountBounded is tryUnmount with a time limit. An unmount can block
// for good — a dead NFS or CIFS server, a FUSE daemon that is gone — and
// this runs after every process is dead, with nothing left to rescue the
// shutdown. Past umountTimeout the mount is detached instead and the
// stuck call is left behind.
func unmountBounded(e mountEntry, logger *logging.Logger) unmountState {
	done := make(chan unmountState, 1)
	go func() { done <- tryUnmount(e, logger) }()
	select {
	case state := <-done:
		return state
	case <-time.After(umountTimeout):
	}
	detachStuck(e, logger)
	return unmountTimedOut
}

// detachStuck detaches a mount an unmount of which did not return.
func detachStuck(e mountEntry, logger *logging.Logger) {
	logger.Error("Unmounting %s timed out after %v, detaching it", e.target, umountTimeout)
	detached := make(chan error, 1)
	umount := unmountFunc
	go func() { detached <- umount(e.target, int(unix.MNT_DETACH)) }()
	select {
	case err := <-detached:
		if err != nil {
			logger.Debug("Lazy unmount of %s: %v", e.target, err)
		}
	case <-time.After(umountTimeout):
		logger.Error("Detaching %s timed out too, leaving it", e.target)
	}
}

// detachBounded is the last resort for a busy mount (detachBusy), after
// one more plain unmount with retry, in the time limit of unmountBounded.
// It reports whether the mount is gone from its path.
func detachBounded(e mountEntry, retry bool, logger *logging.Logger) bool {
	done := make(chan bool, 1)
	go func() {
		if retry {
			if state := tryUnmount(e, logger); state != unmountBusy {
				done <- state == unmountDone
				return
			}
		}
		done <- detachBusy(e, logger)
	}()
	select {
	case gone := <-done:
		return gone
	case <-time.After(umountTimeout):
	}
	detachStuck(e, logger)
	return true
}

// isNetworkFS reports a filesystem whose server may be gone at shutdown:
// systemd's @network set plus the FUSE network filesystems it names.
func isNetworkFS(fstype string) bool {
	fstype = strings.TrimPrefix(fstype, "fuse.")
	switch fstype {
	case "afs", "ceph", "cifs", "gfs", "gfs2", "ncp", "ncpfs", "nfs", "nfs4",
		"ocfs2", "orangefs", "pvfs2", "smb3", "smbfs",
		"davfs", "glusterfs", "lustre", "sshfs":
		return true
	}
	return false
}

// tryUnmount unmounts e if it is not in use.
func tryUnmount(e mountEntry, logger *logging.Logger) unmountState {
	// For a network filesystem the unmount is MNT_FORCE, which aborts
	// requests pending on a dead server instead of waiting on them
	// (systemd's shutdown forces every non-lazy unmount).
	flags := 0
	if isNetworkFS(e.fstype) {
		flags = unix.MNT_FORCE
	}
	switch err := unmountFunc(e.target, flags); err {
	case nil:
		logger.Debug("Unmounted %s", e.target)
		return unmountDone
	case syscall.EINVAL, syscall.ENOENT:
		// No mount at the path: raced with a lazy parent unmount, or
		// hidden under a later mount, which a further round takes off.
		return unmountGone
	default:
		return unmountBusy
	}
}

// detachBusy takes a mount in use off its path with a lazy detach, so
// that it does not keep its parent busy in turn, and reports whether
// that worked. Where it did not the mount is remounted read-only.
func detachBusy(e mountEntry, logger *logging.Logger) bool {
	if err := unmountFunc(e.target, int(unix.MNT_DETACH)); err == nil {
		logger.Debug("Lazy-unmounted %s", e.target)
		return true
	}

	// Not in a container: the remount is the superblock's, not this
	// mount's, so a bind mount from the host would turn the host's file
	// system read-only (systemd skips it there too).
	if inContainerFunc() {
		logger.Debug("Failed to clean up %s: in a container, not remounted read-only", e.target)
		return false
	}

	// Last resort: remount read-only so pending writes are flushed and
	// the filesystem is safe to abandon.
	if err := mountFunc("", e.target, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
		logger.Debug("Failed to clean up %s: %v", e.target, err)
	} else {
		logger.Debug("Remounted %s read-only", e.target)
	}
	return false
}

// swapOff reads /proc/swaps and disables each swap device via the
// swapoff(2) syscall. Replaces the previous exec of /sbin/swapoff -a.
// It reports whether any was disabled, which lets go of a swap file.
func swapOff(logger *logging.Logger) (freed bool) {
	logger.Info("Disabling swap...")

	devs, err := readSwaps(swapsProcPath)
	if err != nil {
		logger.Debug("Cannot read %s: %v", swapsProcPath, err)
		return false
	}

	for _, dev := range devs {
		freed = swapoffBounded(dev, logger) || freed
	}
	return freed
}

// swapoffTimeout bounds one swapoff, like umountTimeout one unmount.
var swapoffTimeout = 90 * time.Second

// swapoffBounded disables one swap area, waiting at most swapoffTimeout.
// swapoff(2) reads every page in use back in, which waits for good on a
// device the stopped network carried (iSCSI, nbd), and this is PID 1 with
// every other process dead. Past the limit the call is left behind:
// nothing in swap is needed after the reboot, so going on loses nothing.
func swapoffBounded(dev string, logger *logging.Logger) bool {
	done := make(chan error, 1)
	swapoff := swapoffFunc
	go func() { done <- swapoff(dev) }()
	timer := time.NewTimer(swapoffTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			logger.Debug("swapoff(%s): %v", dev, err)
		} else {
			logger.Debug("Swap disabled: %s", dev)
		}
		return err == nil
	case <-timer.C:
		logger.Error("Disabling swap on %s timed out after %v, going on without it", dev, swapoffTimeout)
		return false
	}
}

// readSwaps parses /proc/swaps and returns the device path of every
// active swap area. The first line (header) is skipped.
func readSwaps(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseSwaps(f)
}

func parseSwaps(r io.Reader) ([]string, error) {
	var devices []string
	scanner := bufio.NewScanner(r)
	first := true
	for scanner.Scan() {
		if first {
			first = false
			continue
		}
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 {
			continue
		}
		devices = append(devices, unescapeMount(fields[0]))
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return devices, nil
}
