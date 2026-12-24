// Package switchroot implements the initramfs → real-root transition
// pattern used by systems that boot slinit as PID 1 inside an
// initramfs. The initramfs does the platform-specific work (decrypt
// LUKS, assemble LVM, wait for networked storage, mount the real
// root at /newroot) and then hands off to slinit-in-newroot by
// calling Do, which:
//
//  1. Stops all initramfs services cleanly.
//  2. Kills any lingering processes (SIGTERM then SIGKILL) but root's
//     storage daemons (argv[0] starts with '@').
//  3. Moves /dev, /proc, /sys, /run into the new root via MS_MOVE.
//  4. chdir(newroot), mount --move newroot / , chroot("."), chdir(/).
//  5. If the old root was ramfs/tmpfs (initramfs), deletes its
//     contents to free RAM before the exec. Only now: a move that
//     fails must leave an initramfs to repair it from.
//  6. syscall.Exec(newinit, argv, environ) — PID 1 stays PID 1,
//     the kernel keeps its init reference intact.
//
// finit-parity (Finit `switch_root` in src/initramfs.c). Deliberate
// divergences from finit:
//   - Precheck is a distinct function returning a text reason, so
//     the control-socket handler can relay the reason back to the
//     client BEFORE the point of no return.
//   - Go's *os.File finalizers would fight with the chroot; we use
//     raw syscall.Open / unix.Mount / syscall.Exec exclusively past
//     Precheck to keep the runtime out of the picture.
package switchroot

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/killsweep"
	"github.com/sunlightlinux/slinit/internal/safepath"
	"github.com/sunlightlinux/slinit/internal/util"
	"github.com/sunlightlinux/slinit/pkg/hooks"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"golang.org/x/sys/unix"
)

const (
	// defaultInit is the executable slinit hands off to when the
	// caller doesn't specify one. Matches systemd + finit.
	defaultInit = "/sbin/init"

	// killSettle is the delay between the SIGTERM sweep and the
	// SIGKILL sweep. 500 ms matches finit + gives most processes
	// enough time to cascade-stop through their signal handlers
	// before we cut them off.
	killSettle = 500 * time.Millisecond
)

// ErrNotPID1 is returned by Precheck when the caller isn't PID 1.
// switch-root is only meaningful from an initramfs-hosted init:
// running it from a normal shell or a container manager would
// disconnect user sessions from the mounts they're watching.
var ErrNotPID1 = errors.New("switch-root: must be PID 1")

// Hookable primitives — all default to the real syscalls. Tests
// override these to exercise the control flow without touching the
// running system.
var (
	// mountFunc mirrors unix.Mount(source, target, fstype, flags, data).
	mountFunc = unix.Mount
	// pivotChrootFunc encapsulates the chdir+mount-move+chroot+chdir
	// dance so tests can validate the sequence without actually
	// chroot()ing the test binary.
	pivotChrootFunc = defaultPivotChroot
	// killAllFunc broadcasts a signal to every non-init process but the
	// storage daemons. Test double records the signal.
	killAllFunc = defaultKillAll
	// reapFunc drains any zombie children with waitpid(-1, WNOHANG)
	// until none remain.
	reapFunc = defaultReap
	// execFunc replaces the current process with newinit. Defaults
	// to syscall.Exec; test double records the args and returns.
	execFunc = syscall.Exec
	// sleepFunc controls the settle between SIGTERM and SIGKILL.
	// Overridable so tests don't wait real time.
	sleepFunc = time.Sleep
	// removeAllFunc deletes the old-root contents when the old root
	// is initramfs. Best-effort — errors here don't fail the switch;
	// they just cost some RAM until the process re-execs.
	removeAllFunc = defaultRemoveOldRoot
	// hooksRunFunc fires operator-supplied switch-root scripts from
	// /etc/slinit/hooks.d/switch-root/*. Hookable so tests exercise
	// the call site without touching /etc.
	hooksRunFunc = func(point string, logger *logging.Logger) (int, int) {
		return hooks.Run(point, logger)
	}
)

// Precheck validates a switch-root request without side effects, so
// the control-socket handler can reject a bad request cleanly
// (RplyBadReq + text reason) before committing to teardown. Returns
// the resolved newinit (with defaulting applied) so the caller and
// Do agree on the path.
func Precheck(newroot, newinit string) (string, error) {
	if newroot == "" {
		return "", errors.New("newroot: empty")
	}
	if !filepath.IsAbs(newroot) {
		return "", fmt.Errorf("newroot: %q not absolute", newroot)
	}
	if newinit == "" {
		newinit = defaultInit
	}
	if !filepath.IsAbs(newinit) {
		return "", fmt.Errorf("newinit: %q not absolute", newinit)
	}
	if os.Getpid() != 1 {
		return newinit, ErrNotPID1
	}
	return newinit, checkNewRoot(newroot, newinit)
}

// checkNewRoot is the part of Precheck that looks at the disk.
func checkNewRoot(newroot, newinit string) error {
	// Verify newroot is a directory.
	newSt, err := os.Stat(newroot)
	if err != nil {
		return fmt.Errorf("newroot: stat %s: %w", newroot, err)
	}
	if !newSt.IsDir() {
		return fmt.Errorf("newroot: %s is not a directory", newroot)
	}
	// Verify newroot is on a different filesystem than / — the whole
	// point is switching filesystems, and forgetting to mount the
	// real root beforehand is the #1 initramfs bug.
	oldSt, err := os.Stat("/")
	if err != nil {
		return fmt.Errorf("newroot: stat /: %w", err)
	}
	newSys, newOk := newSt.Sys().(*syscall.Stat_t)
	oldSys, oldOk := oldSt.Sys().(*syscall.Stat_t)
	if !newOk || !oldOk {
		return errors.New("newroot: unable to compare filesystem devices")
	}
	if newSys.Dev == oldSys.Dev {
		return fmt.Errorf("newroot: %s is not a mount point (same device as /)", newroot)
	}
	// A directory inside a mounted filesystem has another device than /
	// too, but mount --move takes only the root of a mount: it would
	// fail after the services and every process are gone.
	if root, err := mountRoot(newroot); err == nil && !root {
		return fmt.Errorf("newroot: %s is not a mount point", newroot)
	}
	return checkInit(newroot, newinit)
}

// mountRoot reports whether path, or what it is a symlink to, is the
// root of a mount; an error when the kernel cannot say (before 5.8).
func mountRoot(path string) (bool, error) {
	var stx unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_BASIC_STATS, &stx); err != nil {
		return false, err
	}
	if stx.Attributes_mask&unix.STATX_ATTR_MOUNT_ROOT == 0 {
		return false, errors.New("statx does not report mount roots")
	}
	return stx.Attributes&unix.STATX_ATTR_MOUNT_ROOT != 0, nil
}

// checkInit verifies that newinit exists under newroot, is a regular
// file and is executable. Missing init here = the operator forgot to
// install the real userspace before triggering the switch — a common
// initramfs mistake.
//
// The path is resolved with newroot as /, as the exec will: an absolute
// symlink (/sbin/init -> /usr/lib/systemd/systemd) was followed in the
// initramfs, where its target is missing, or is another file.
func checkInit(newroot, newinit string) error {
	initPath := filepath.Join(newroot, newinit)
	var st unix.Stat_t
	err := statInRoot(newroot, newinit, &st)
	if errors.Is(err, unix.EPERM) {
		// A seccomp filter that refuses openat2.
		err = unix.Stat(initPath, &st)
	}
	if err != nil {
		return fmt.Errorf("newinit: stat %s: %w", initPath, err)
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("newinit: %s is not a regular file", initPath)
	}
	if st.Mode&0111 == 0 {
		return fmt.Errorf("newinit: %s is not executable", initPath)
	}
	return nil
}

// statInRoot is stat(2) of path in a process whose root is root.
func statInRoot(root, path string, st *unix.Stat_t) error {
	fd, err := safepath.OpenInRoot(root, path, unix.O_PATH)
	if err != nil {
		var pe *os.PathError
		if errors.As(err, &pe) {
			return pe.Err // the caller names the path
		}
		return err
	}
	defer unix.Close(fd)
	return unix.Fstat(fd, st)
}

// Do performs the switch-root transition. Does NOT return on
// success — the new init is exec'd in place. An error comes back with
// every process gone, unless it is stopServices's own; cmd/slinit then
// starts a rescue shell.
//
// Precondition: Precheck must have returned nil for the same
// arguments. Do re-checks the fast invariants (PID 1, newroot
// stat) but not every disk-touching step — the caller committed
// after the precheck.
//
// An error from stopServices ends the switch with nothing touched yet.
//
// settle, if not nil, waits for the writes PID 1 still has under way, with
// a limit. Its error ends the switch before a mount is moved: the exec
// waits for every thread, for good if one is in a write to a disk that does
// not answer, and by then there is no root to go back to.
func Do(newroot, newinit string, logger *logging.Logger, stopServices, settle func() error) error {
	// Re-check PID 1 defensively.
	if os.Getpid() != 1 {
		return ErrNotPID1
	}
	if newinit == "" {
		newinit = defaultInit
	}

	logger.Warn("switch-root: transitioning to %s (init=%s)", newroot, newinit)

	// 0. Operator-supplied switch-root hooks — /etc/slinit/hooks.d/
	// switch-root/*. Run before teardown so scripts see the
	// initramfs in a coherent state (services still up, /newroot
	// mounted). Typical use: last-chance logging, TPM PCR extends,
	// LUKS re-key ceremonies. Best-effort; script failures don't
	// gate the switch. finit-parity for HOOK_SWITCH_ROOT.
	hooksRunFunc("switch-root", logger)

	// 1. Bring services down cleanly. The caller provides the
	//    shutdown hook so this package doesn't need to know about
	//    pkg/service internals; slinit's main wires it to the same
	//    orderly stop the reboot path uses.
	if stopServices != nil {
		logger.Info("switch-root: stopping services")
		if err := stopServices(); err != nil {
			return fmt.Errorf("switch-root: %w", err)
		}
	}

	// 2. SIGTERM every process except PID 1 and storage daemons (kernel does not deliver
	//    signal 1 sends to us). Wait killSettle. Then SIGKILL any
	//    holdouts. Same pattern as pkg/shutdown.KillAllProcesses,
	//    but we don't reuse that entrypoint because it's tied to the
	//    shutdown code path which finishes with reboot(2).
	logger.Info("switch-root: signalling all processes (SIGTERM)")
	killAllFunc(unix.SIGTERM, logger)
	sleepFunc(killSettle)
	logger.Info("switch-root: signalling all processes (SIGKILL)")
	killAllFunc(unix.SIGKILL, logger)
	reapFunc()

	// With the processes gone, which may have held a lock it waits for.
	if settle != nil {
		if err := settle(); err != nil {
			return fmt.Errorf("switch-root: %w", err)
		}
	}

	// Capture old root device before we start moving mounts — the
	// initramfs cleanup step below needs it to identify "files that
	// still belong to old root" vs "files that moved into newroot".
	var oldRootStat unix.Stat_t
	if err := unix.Stat("/", &oldRootStat); err != nil {
		return fmt.Errorf("switch-root: stat /: %w", err)
	}
	oldRootDev := oldRootStat.Dev
	// The way back to the old root's files once / is the new one.
	oldRoot, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("switch-root: open /: %w", err)
	}
	defer unix.Close(oldRoot)

	// The kernel refuses MS_MOVE of a mount whose parent is shared, and
	// anything run in the initramfs may have made / so.
	if err := mountFunc("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		logger.Warn("switch-root: making / private: %v", err)
	}

	// 3. Move virtual filesystems into newroot. Try all four even
	//    if one fails — a bad /dev shouldn't also skip /proc, /sys,
	//    /run. mount --move is atomic; the mount vanishes from the
	//    old namespace and reappears at the new path in the same
	//    kernel op.
	logger.Info("switch-root: moving virtual filesystems")
	for _, m := range []string{"/dev", "/proc", "/sys", "/run"} {
		if err := moveMount(m, newroot, oldRootDev); err != nil {
			// Log-and-continue: a partial move is recoverable in
			// principle (new-root's own devtmpfs etc. may take over)
			// and we've already killed userspace, so we can't reply.
			logger.Error("switch-root: %v", err)
		}
	}

	// 4. Perform the actual pivot: chdir newroot, mount --move to /,
	//    chroot, chdir. Broken into a hookable helper so tests can
	//    validate the sequence without changing the test binary's
	//    root.
	if err := pivotChrootFunc(newroot); err != nil {
		// Back where they were, /dev/console for one: what is left to
		// do is done from the old root.
		for _, m := range []string{"/dev", "/proc", "/sys", "/run"} {
			if root, rerr := mountRoot(filepath.Join(newroot, m)); rerr == nil && root {
				_ = mountFunc(filepath.Join(newroot, m), m, "", unix.MS_MOVE, "")
			}
		}
		return fmt.Errorf("switch-root: pivot failed: %w", err)
	}

	// 5. If the old root is initramfs (ramfs/tmpfs), free that RAM by
	//    deleting the old-root contents. Best-effort — errors here
	//    cost some RAM but don't fail the switch. After the pivot, as
	//    systemd does it: deleted before it, a pivot that failed left
	//    PID 1 with neither root.
	removeAllFunc(logger, oldRoot)

	// 6. Reopen /dev/console → stdin/stdout/stderr in the new root.
	//    The old console fd was pointing at the initramfs /dev/console
	//    which is now moved-in-place at newroot/dev/console (post-
	//    mount-move) and the chroot rebinds "/" so /dev/console
	//    resolves under the new root. Best-effort.
	if fd, err := syscall.Open("/dev/console", syscall.O_RDWR, 0); err == nil {
		_ = util.Dup2(fd, 0)
		_ = util.Dup2(fd, 1)
		_ = util.Dup2(fd, 2)
		if fd > 2 {
			_ = syscall.Close(fd)
		}
	}

	// 7. Exec the new init. env carries whatever the initramfs slinit
	//    exported — the new init picks up its own env from /etc/…
	//    files as it starts. argv[0] is the init path itself, mirroring
	//    how the kernel would have invoked it on a normal boot.
	logger.Warn("switch-root: executing %s", newinit)
	if err := execFunc(newinit, []string{newinit}, os.Environ()); err != nil {
		return fmt.Errorf("switch-root: exec %s: %w", newinit, err)
	}
	// Unreachable on success.
	return errors.New("switch-root: exec returned unexpectedly")
}

// moveMount performs `mount --move oldpath newroot/oldpath` when
// oldpath is actually a mount point (device differs from /). No-ops
// on plain directories so re-invoking after a partial move is safe.
func moveMount(oldpath, newroot string, oldRootDev uint64) error {
	var st unix.Stat_t
	if err := unix.Stat(oldpath, &st); err != nil {
		return nil // not mounted, skip silently
	}
	if st.Dev == oldRootDev {
		return nil // plain directory on old root, no move needed
	}
	newpath := filepath.Join(newroot, oldpath)
	// Ensure the target directory exists — under a fresh newroot the
	// tree may not have /proc etc. pre-created.
	if err := os.MkdirAll(newpath, 0o755); err != nil {
		return fmt.Errorf("move %s → %s: mkdir target: %w", oldpath, newpath, err)
	}
	if err := mountFunc(oldpath, newpath, "", unix.MS_MOVE, ""); err != nil {
		return fmt.Errorf("move %s → %s: %w", oldpath, newpath, err)
	}
	return nil
}

// defaultPivotChroot implements the chdir + mount-move + chroot +
// chdir sequence that makes newroot the new / . Deliberately does
// NOT use PivotRoot(2): pivot_root requires both paths to be mount
// points AND requires an existing put_old, which the initramfs
// workflow doesn't guarantee — the initramfs is a ramfs (not a
// mount point in the pivot_root sense). Match finit's approach:
// mount --move newroot /, then chroot. This works for initramfs +
// initrd + a plain real-fs newroot alike.
func defaultPivotChroot(newroot string) error {
	if err := os.Chdir(newroot); err != nil {
		return fmt.Errorf("chdir %s: %w", newroot, err)
	}
	if err := mountFunc(newroot, "/", "", unix.MS_MOVE, ""); err != nil {
		return fmt.Errorf("mount --move %s /: %w", newroot, err)
	}
	if err := syscall.Chroot("."); err != nil {
		return fmt.Errorf("chroot .: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return fmt.Errorf("chdir /: %w", err)
	}
	return nil
}

// sweep is what the kill step works on. For tests.
var sweep = killsweep.Sweep{Proc: "/proc", Self: 1, Kill: syscall.Kill}

// defaultKillAll sends signo to every process except PID 1 and the
// storage daemons the new root needs, which an initramfs started for it.
func defaultKillAll(signo unix.Signal, logger *logging.Logger) {
	sweep.Signal(signo, logger)
}

// defaultReap drains any zombie children left behind by the SIGKILL
// sweep so their pid slots free before the exec.
func defaultReap() {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if err != nil || pid <= 0 {
			return
		}
	}
}

// defaultRemoveOldRoot is the initramfs cleanup pass, on the old root
// that oldRoot is an open directory of. Only fires when that is a ramfs
// or a tmpfs — we mustn't rm the contents of a real block-device root.
// Best-effort; errors log-and-continue.
func defaultRemoveOldRoot(logger *logging.Logger, oldRoot int) {
	var sfs unix.Statfs_t
	if err := unix.Fstatfs(oldRoot, &sfs); err != nil {
		return
	}
	if int64(sfs.Type) != unix.RAMFS_MAGIC && int64(sfs.Type) != unix.TMPFS_MAGIC {
		return
	}
	// Remove the old root's own files the way util-linux and busybox
	// switch_root do: recurse, lstat every entry, and only touch
	// entries on the same device as the root. Anything else is a
	// mount left under the old root and is never descended into.
	var st unix.Stat_t
	if err := unix.Fstat(oldRoot, &st); err != nil {
		logger.Warn("switch-root: cleanup: stat old root: %v", err)
		return
	}
	removeSameDev(logger, oldRoot, "/", st.Dev)
}

// removeSameDev deletes the contents of the directory dir that live on
// device dev, recursing into same-device directories only. It goes by
// descriptor, as no path leads to the old root any more; name is for
// the log.
func removeSameDev(logger *logging.Logger, dir int, name string, dev uint64) {
	// Of its own, for the reading: Readdirnames moves the offset, and
	// the os.File closes what it is given.
	fd, err := unix.Openat(dir, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		logger.Info("switch-root: cleanup: open %s: %v", name, err)
		return
	}
	f := os.NewFile(uintptr(fd), name)
	entries, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		logger.Info("switch-root: cleanup: readdir %s: %v", name, err)
	}
	for _, e := range entries {
		p := filepath.Join(name, e)
		var st unix.Stat_t
		if err := unix.Fstatat(dir, e, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil || st.Dev != dev {
			continue
		}
		flags := 0
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			sub, err := unix.Openat(dir, e, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
			if err != nil {
				logger.Info("switch-root: cleanup: open %s: %v", p, err)
				continue
			}
			removeSameDev(logger, sub, p, dev)
			unix.Close(sub)
			flags = unix.AT_REMOVEDIR
		}
		if err := unix.Unlinkat(dir, e, flags); err != nil {
			logger.Info("switch-root: cleanup: %s: %v", p, err)
		}
	}
}
