package shutdown

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A package update replaces /usr/bin/slinit by renaming a new file over
// it. The slinit that is running keeps the old file, now without a name,
// until it exits, and PID 1 never exits. The kernel refuses to remount a
// filesystem read-only while it holds a file that is unlinked and still
// open (sb_prepare_remount_readonly, EBUSY), so the first shutdown after
// every slinit update left the root filesystem writable: ext4 replayed
// its journal at the next boot ("recovery required on readonly
// filesystem"). A replaced libc that slinit still maps does the same.
//
// Only a new program image lets go of those files. So when slinit sees
// it is such an image, it copies itself into memory and executes the
// copy for the last part of the shutdown: the shutdown hook, swapoff,
// the unmounts, the sync and the reboot call. It is its own copy, not
// the file now on disk, which may be any version and need not know how
// to take over a shutdown. systemd gets the same effect by executing
// systemd-shutdown.

// ResumeArg is the first argument of a slinit executed to finish a
// shutdown; the second is the state. See Resume.
const ResumeArg = "--resume-shutdown"

// finalState is what the last part of the shutdown needs from the image
// that started it. Everything else that part reads is the package's
// default in a fresh image, or is found again there (the container
// check, the kernel command line); what it must not lose is in here.
// Type is also what a crash of the fresh image ends in.
type finalState struct {
	Type           service.ShutdownType `json:"type"`
	Sync           bool                 `json:"sync"`
	RebootDelay    time.Duration        `json:"reboot_delay,omitempty"`
	WatchdogReboot bool                 `json:"watchdog_reboot,omitempty"`
	WatchdogWait   time.Duration        `json:"watchdog_wait,omitempty"`
	WatchdogFD     int                  `json:"watchdog_fd,omitempty"`
	RebootArg      *string              `json:"reboot_arg,omitempty"`
	ConsoleLevel   logging.Level        `json:"console_level"`
}

// beforeFreshImage runs right before the copy is executed. cmd/slinit
// stops the catch-all logger in it, which puts fd 1 and 2 back on the
// console: the pipe they were on loses its reader with this image.
var beforeFreshImage func()

// SetBeforeFreshImage installs the function run before slinit executes
// a copy of itself to finish a shutdown.
func SetBeforeFreshImage(fn func()) { beforeFreshImage = fn }

// beforeReboot runs right before the reboot call of a shutdown that no fresh
// image finishes. cmd/slinit has the catch-all logger write out in it what
// still is in its pipe: the kernel does not wait for that, and the last lines
// (a hook that failed, a file system that stayed busy) were lost.
var beforeReboot = func() {}

// SetBeforeReboot installs the function run before the reboot call.
func SetBeforeReboot(fn func()) { beforeReboot = fn }

var (
	selfExePath  = "/proc/self/exe"
	selfMapsPath = "/proc/self/maps"

	staleImageFunc = staleImage
	freshImageFunc = execFreshImage
)

// staleImage reports whether this process holds a file that has been
// deleted: its own binary, or a library it maps.
func staleImage() bool {
	var st unix.Stat_t
	if err := unix.Stat(selfExePath, &st); err == nil && st.Nlink == 0 {
		return true
	}
	data, err := os.ReadFile(selfMapsPath)
	return err == nil && mapsHoldDeletedFile(data)
}

// mapsHoldDeletedFile reports whether a /proc/PID/maps text has a
// mapping of a deleted file on a filesystem. Memory files (memfd, SysV
// and POSIX shared memory, /dev/zero) are "deleted" by construction and
// hold nothing back.
func mapsHoldDeletedFile(maps []byte) bool {
	for _, line := range bytes.Split(maps, []byte("\n")) {
		if !bytes.HasSuffix(line, []byte(" (deleted)")) {
			continue
		}
		f := bytes.Fields(line)
		if len(f) < 6 {
			continue
		}
		path := f[5]
		if path[0] != '/' || bytes.HasPrefix(path, []byte("/memfd:")) ||
			bytes.HasPrefix(path, []byte("/dev/")) || bytes.HasPrefix(path, []byte("/SYSV")) {
			continue
		}
		return true
	}
	return false
}

// memfdCreate is memfd_create(2), replaced in tests.
var memfdCreate = unix.MemfdCreate

// executableMemfd is a close-on-exec memory file that can be executed.
// With vm.memfd_noexec=1, which hardening guides set, the kernel makes
// one executable only when asked to; before Linux 6.3 it does not know
// the flag, and needs none.
func executableMemfd(name string) (int, error) {
	fd, err := memfdCreate(name, unix.MFD_CLOEXEC|unix.MFD_EXEC)
	if errors.Is(err, unix.EINVAL) {
		fd, err = memfdCreate(name, unix.MFD_CLOEXEC)
	}
	return fd, err
}

// execFreshImage copies the running binary into a memory file and
// executes it with the state of the shutdown. It returns only when that
// failed; the caller then finishes the shutdown itself.
func execFreshImage(st finalState, logger *logging.Logger) error {
	src, err := os.Open(selfExePath)
	if err != nil {
		return err
	}
	defer src.Close()
	fd, err := executableMemfd("slinit-shutdown")
	if err != nil {
		return fmt.Errorf("memfd_create: %w", err)
	}
	mem := os.NewFile(uintptr(fd), "slinit-shutdown")
	defer mem.Close()
	if _, err := io.Copy(mem, src); err != nil {
		return fmt.Errorf("copying the binary: %w", err)
	}

	// The watchdog left armed for a reboot goes with us: closing it
	// here would hand the guard to chance.
	if heldWatchdog != nil {
		wfd := int(heldWatchdog.Fd())
		if _, err := unix.FcntlInt(uintptr(wfd), unix.F_SETFD, 0); err == nil {
			st.WatchdogFD = wfd
			// For the exec only. When it fails, this image runs the
			// shutdown hook and the system-shutdown scripts next,
			// and they are not to inherit the device.
			defer unix.CloseOnExec(wfd)
		}
	}
	arg, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if beforeFreshImage != nil {
		beforeFreshImage()
	}
	// Should the exec fail, this image goes on with the shutdown.
	logger.GuardConsole(stderrPath)
	path := "/proc/self/fd/" + strconv.Itoa(fd)
	return execFunc(path, []string{"slinit", ResumeArg, string(arg)}, os.Environ())
}

// resumeErrOutput is where the fresh image logs when it has no state to
// take a console level from; nil for the logger's default. For tests.
var resumeErrOutput io.Writer

// stderrPath is the console behind fd 2, once the catch-all logger has
// given that back or in the fresh image, which never had one.
const stderrPath = "/proc/self/fd/2"

// resumeLogger is the fresh image's logger. There is no catch-all logger
// behind fd 2 here to take the lines: PID 1 stood still at the first one
// to a console that had stopped, with nothing unmounted.
func resumeLogger(level logging.Level) *logging.Logger {
	logger := logging.New(level)
	logger.GuardConsole(stderrPath)
	return logger
}

// errNotPID1 keeps a stray --resume-shutdown from rebooting a machine.
var errNotPID1 = errors.New("only PID 1 resumes a shutdown")

// Resume finishes the shutdown described by state, the argument that
// followed ResumeArg. It returns only when this is not PID 1. As PID 1
// with a state it cannot use it reboots.
func Resume(state string) error {
	if getpidFunc() != 1 {
		return errNotPID1
	}
	var st finalState
	err := json.Unmarshal([]byte(state), &st)
	if err != nil {
		err = fmt.Errorf("shutdown state: %w", err)
	} else if st.Type < service.ShutdownHalt || !st.ConsoleLevel.Valid() {
		err = fmt.Errorf("shutdown state: type %d, level %d", st.Type, st.ConsoleLevel)
	}
	if err != nil {
		// Nothing to go back to: what follows in main is a boot, and
		// PID 1 got here out of a shutdown that has killed everything
		// and may have unmounted half. The same last part, to a
		// reboot, with the package's defaults.
		holdShutdownSignals()
		NoteShutdown(service.ShutdownReboot)
		logger := resumeLogger(logging.LevelInfo)
		if resumeErrOutput != nil {
			logger.SetOutput(resumeErrOutput)
		}
		logger.Error("%s: %v; rebooting", ResumeArg, err)
		finishShutdown(service.ShutdownReboot, logger)
		return nil // not reached
	}
	holdShutdownSignals()
	// A crash from here on ends in this shutdown (see NoteShutdown):
	// what the first image noted went with it.
	NoteShutdown(st.Type)
	syncEnabled = st.Sync
	rebootDelay = st.RebootDelay
	watchdogRebootEnabled = st.WatchdogReboot
	if st.WatchdogWait > 0 {
		watchdogRebootTimeout = st.WatchdogWait
	}
	if st.WatchdogFD > 2 {
		unix.CloseOnExec(st.WatchdogFD)
		heldWatchdog = os.NewFile(uintptr(st.WatchdogFD), "watchdog")
	}
	rebootArgument.Store(st.RebootArg)

	logger := resumeLogger(st.ConsoleLevel)
	logger.Info("Shutdown continues in a fresh image: the running slinit or a library had been replaced on disk")
	finishShutdown(st.Type, logger)
	return nil // not reached: finishShutdown holds
}

// freshImageAllowed is set by the program that knows ResumeArg.
var freshImageAllowed atomic.Bool

// AllowFreshImage lets Execute finish a shutdown from a copy of the
// running binary. Only for a program whose main handles ResumeArg,
// which is slinit: slinit-shutdown --system runs Execute too, can be
// PID 1, and would execute itself with an argument it rejects - the
// exit of PID 1.
func AllowFreshImage() { freshImageAllowed.Store(true) }

// continueInFreshImage hands the rest of the shutdown to a copy of this
// binary when this image holds deleted files. It returns when there is
// no need, or when the exec failed.
func continueInFreshImage(shutdownType service.ShutdownType, logger *logging.Logger) {
	if !freshImageAllowed.Load() || getpidFunc() != 1 || !staleImageFunc() {
		return
	}
	// Not beside a crash path, which is on its own way to the reboot
	// call: the exec would end its deadline and wait for its sync, for
	// good if that sync hangs.
	if crashLatch.Load() {
		return
	}
	// Nor with a write left behind (writeLate, settleUtmpWrites,
	// settleStateWrites) or a close, whose thread the exec would wait for.
	settleUtmpWrites(logger)
	settleStateWrites(logger)
	if !lateWriteStuck.Load() {
		beforeExec()
		settleCloses(logger)
	}
	if lateWriteStuck.Load() {
		logger.Warn("Not continuing the shutdown in a fresh image: a write or a close is still under way (a filesystem holding the replaced file cannot be remounted read-only)")
		return
	}
	st := finalState{
		Type:           shutdownType,
		Sync:           syncEnabled,
		RebootDelay:    rebootDelay,
		WatchdogReboot: watchdogRebootEnabled,
		WatchdogWait:   watchdogRebootTimeout,
		RebootArg:      rebootArgument.Load(),
		ConsoleLevel:   logger.Level(),
	}
	logger.Info("slinit or a library it uses was replaced on disk; finishing the shutdown from a copy in memory")
	err := freshImageFunc(st, logger)
	logger.Warn("Could not continue the shutdown in a fresh image: %v (a filesystem holding the replaced file cannot be remounted read-only)", err)
}
