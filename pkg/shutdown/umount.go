package shutdown

import (
	"bufio"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"github.com/sunlightlinux/slinit/internal/crashguard"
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
	unmountFunc = pid1Unmount
	mountFunc   = pid1Mount
	swapoffFunc = pid1Swapoff
)

// The real calls behind the seams above refuse to act for anything but
// PID 1 (of the machine or of a namespace): they take paths out of the
// mount and swap tables, and nothing else has business unmounting what
// is listed there - except a program that was asked to do exactly that
// and says so with AllowOutsidePID1.
func pid1Unmount(target string, flags int) error {
	if !mayActOnMounts() {
		return syscall.EPERM
	}
	return syscall.Unmount(target, flags)
}

func pid1Mount(source, target, fstype string, flags uintptr, data string) error {
	if !mayActOnMounts() {
		return syscall.EPERM
	}
	return unix.Mount(source, target, fstype, flags, data)
}

func pid1Swapoff(path string) error {
	if !mayActOnMounts() {
		return syscall.EPERM
	}
	return swapoffSyscall(path)
}

var outsidePID1Allowed atomic.Bool

func mayActOnMounts() bool {
	return os.Getpid() == 1 || outsidePID1Allowed.Load()
}

// AllowOutsidePID1 lets the unmount pass of Execute (umount, read-only
// remount, swapoff) act in a process that is not PID 1. Its one caller
// is `slinit-shutdown --system`, the shutdown of a machine with no init
// running, from the main function and on the administrator's word.
// Nothing sets it by default, so a test binary, or any other program
// linking this package, still cannot unmount the host by accident.
//
// The kill(-1) sweep is not covered: from a process that is not PID 1
// it would take the caller's own session, and KillAllProcesses goes on
// refusing it.
func AllowOutsidePID1() { outsidePID1Allowed.Store(true) }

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
//     /usr was detached lazily instead, never read-only, and the
//     system-shutdown scripts that run next had no /usr/bin/sh.
//   - /proc, /sys, /dev and /run, and what is mounted below the first
//     three. Nothing in them needs writing back, and what follows the
//     unmount pass still uses them: those scripts, and the final sync,
//     which reads /proc/meminfo to tell a slow sync from a hung one.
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
var inContainerFunc = func() bool { return service.DetectContainer() != "" }

// unmountAll reads /proc/mounts, sorts it deepest-first, and unmounts
// every entry shouldSkipUnmount does not keep. Busy mounts are remounted
// read-only and detached with MNT_DETACH. Finally /usr,
// when it is a mount of its own, and root are remounted read-only.
// Replaces the previous exec of /bin/umount -a -r.
func unmountAll(logger *logging.Logger) {
	logger.Info("Unmounting filesystems...")

	// Whatever was read is unmounted, and / is remounted read-only even
	// when nothing was: an unreadable table must not leave it writable.
	entries, err := readMounts(unmountProcPath)
	if err != nil {
		logger.Error("Cannot read %s: %v", unmountProcPath, err)
	}

	sortMountsReverse(entries)

	// The type of what is on top at / and /usr: the first met, in this
	// order. A network filesystem is left as it is: there is no journal
	// to keep clean, and the remount can wait on a server the stopped
	// network no longer reaches (systemd skips it for the same reason).
	finalType := map[string]string{}
	for _, e := range entries {
		if shouldSkipUnmount(e) {
			if _, seen := finalType[e.target]; !seen {
				finalType[e.target] = e.fstype
			}
			continue
		}
		unmountBounded(e, logger)
	}

	// Final step: remount /usr and / read-only so a dirty shutdown
	// doesn't force fsck on next boot. Not in a container: the remount
	// is the superblock's, and a superblock shared with the host would
	// go read-only for the host too. systemd's shutdown does not remount
	// in a container either.
	if inContainerFunc() {
		logger.Debug("In a container: / is not remounted read-only")
		return
	}
	if fstype, mounted := finalType["/usr"]; mounted && !isNetworkFS(fstype) {
		remountReadOnlyBounded("/usr", logger)
	}
	if fstype := finalType["/"]; !isNetworkFS(fstype) {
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
	crashguard.Go("shutdown.remountReadOnlyBounded", func() { done <- mount("", target, "", unix.MS_REMOUNT|unix.MS_RDONLY, "") })
	select {
	case err := <-done:
		if err != nil {
			// A warning, not a debug line: nothing else says the
			// filesystem goes down writable, and its journal replay or
			// fsck at the next boot is then the only trace.
			logger.Warn("Remounting %s read-only failed: %v (the filesystem is left writable)", target, err)
		} else {
			logger.Debug("%s remounted read-only", target)
		}
	case <-time.After(umountTimeout):
		logger.Error("Remounting %s read-only timed out after %v, going on without it (the filesystem is left writable)", target, umountTimeout)
	}
}

// umountTimeout bounds one mount's unmount, as systemd's shutdown bounds
// each umount2 with DEFAULT_TIMEOUT_USEC.
var umountTimeout = 90 * time.Second

// unmountBounded is unmountOne with a time limit. An unmount can block
// for good — a dead NFS or CIFS server, a FUSE daemon that is gone — and
// this runs after every process is dead, with nothing left to rescue the
// shutdown. Past umountTimeout the mount is detached instead and the
// stuck call is left behind.
func unmountBounded(e mountEntry, logger *logging.Logger) {
	done := make(chan struct{})
	crashguard.Go("shutdown.unmountBounded", func() {
		unmountOne(e, logger)
		close(done)
	})
	select {
	case <-done:
		return
	case <-time.After(umountTimeout):
	}
	logger.Error("Unmounting %s timed out after %v, detaching it", e.target, umountTimeout)
	detached := make(chan error, 1)
	crashguard.Go("shutdown.unmountBounded", func() { detached <- unmountFunc(e.target, int(unix.MNT_DETACH)) })
	select {
	case err := <-detached:
		if err != nil {
			logger.Debug("Lazy unmount of %s: %v", e.target, err)
		}
	case <-time.After(umountTimeout):
		logger.Error("Detaching %s timed out too, leaving it", e.target)
	}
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

func unmountOne(e mountEntry, logger *logging.Logger) {
	// Clean unmount first. For a network filesystem that is MNT_FORCE,
	// which aborts requests pending on a dead server instead of waiting
	// on them (systemd's shutdown forces every non-lazy unmount).
	flags := 0
	if isNetworkFS(e.fstype) {
		flags = unix.MNT_FORCE
	}
	err := unmountFunc(e.target, flags)
	if err == nil {
		logger.Debug("Unmounted %s", e.target)
		return
	}
	if err == syscall.EINVAL || err == syscall.ENOENT {
		// Not mounted anymore — probably raced with a lazy parent unmount.
		return
	}

	// Busy. Read-only first, as systemd's shutdown remounts before it
	// unmounts: the lazy detach below succeeds on a file system in use,
	// which then stays mounted inside the kernel, read-write, for as
	// long as its user lives - at this point until the reboot syscall.
	// Not for a network file system: nothing of it is left dirty, and
	// the remount can wait on a server that is gone. And not in a
	// container: the remount is the superblock's, not this mount's, so a
	// busy bind mount from the host would turn the host's file system
	// read-only (systemd skips it there too).
	var roErr error
	if !isNetworkFS(e.fstype) && !inContainerFunc() {
		if roErr = mountFunc("", e.target, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); roErr == nil {
			logger.Debug("Remounted busy %s read-only", e.target)
		}
	}

	// Lazy detach, so that it does not keep its parent busy in turn.
	err = unmountFunc(e.target, int(unix.MNT_DETACH))
	switch {
	case roErr != nil && err != nil:
		logger.Warn("Could not unmount %s, and remounting it read-only failed: %v (left mounted writable)", e.target, roErr)
	case roErr != nil:
		// A file open for writing refuses the remount (EBUSY): say so
		// where it is read, this one goes down writable.
		logger.Warn("%s is in use and could not be remounted read-only (%v); detached read-write", e.target, roErr)
	case err != nil:
		logger.Debug("Failed to clean up %s: %v", e.target, err)
	default:
		logger.Debug("Lazy-unmounted %s", e.target)
	}
}

// swapOff reads /proc/swaps and disables each swap device via the
// swapoff(2) syscall. Replaces the previous exec of /sbin/swapoff -a.
func swapOff(logger *logging.Logger) {
	logger.Info("Disabling swap...")

	devs, err := readSwaps(swapsProcPath)
	if err != nil {
		logger.Debug("Cannot read %s: %v", swapsProcPath, err)
		return
	}

	for _, dev := range devs {
		swapoffBounded(dev, logger)
	}
}

// swapoffTimeout bounds one swapoff, like umountTimeout one unmount.
var swapoffTimeout = 90 * time.Second

// swapoffBounded disables one swap area, waiting at most swapoffTimeout.
// swapoff(2) reads every page in use back in, which waits for good on a
// device the stopped network carried (iSCSI, nbd), and this is PID 1 with
// every other process dead. Past the limit the call is left behind:
// nothing in swap is needed after the reboot, so going on loses nothing.
func swapoffBounded(dev string, logger *logging.Logger) {
	done := make(chan error, 1)
	swapoff := swapoffFunc
	crashguard.Go("shutdown.swapoffBounded", func() { done <- swapoff(dev) })
	timer := time.NewTimer(swapoffTimeout)
	defer timer.Stop()
	select {
	case err := <-done:
		if err != nil {
			logger.Debug("swapoff(%s): %v", dev, err)
		} else {
			logger.Debug("Swap disabled: %s", dev)
		}
	case <-timer.C:
		logger.Error("Disabling swap on %s timed out after %v, going on without it", dev, swapoffTimeout)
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
