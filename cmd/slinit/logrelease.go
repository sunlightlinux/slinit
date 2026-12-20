package main

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// releaseLogFiles lets go of the files PID 1 logs to before a shutdown
// unmounts: the --log-file and the catch-all log. Held open for writing
// to the end, each kept its file system busy - no unmount, no read-only
// remount (EBUSY), a reboot with it in use.
//
// The --log-file's descriptor gets stderr put on it instead of being
// closed: one atomic step, safe against a goroutine logging right now,
// and the lines that follow reach the console. The logger goes there by
// itself before, through GuardConsole: without a catch-all logger behind
// it fd 2 is the console, and a line to one that has stopped did not
// return. With --console-dup they reach it already, so /dev/null goes
// there instead of a second copy.
//
// The catch-all log stays when it is on /run's own file system, which
// the unmount pass keeps (its default place).
func releaseLogFiles(logger *logging.Logger, lf *os.File, dupOnConsole bool, cal *logging.CatchAllLogger) {
	calPinned := false
	if cal != nil {
		dev, ok := cal.FileDev()
		calPinned = ok && !onKeptRun(dev)
	}
	if lf == nil && !calPinned {
		return
	}
	// The last line the files get.
	logger.Info("Closing the log file; the rest of the shutdown is logged to the console")
	if lf != nil {
		src := 2
		if dupOnConsole {
			if null, err := unix.Open("/dev/null", unix.O_WRONLY|unix.O_CLOEXEC, 0); err == nil {
				defer unix.Close(null)
				src = null
			}
		}
		if src == 2 {
			logger.SetOutput(os.Stderr)
			logger.GuardConsole("/proc/self/fd/2")
		}
		_ = unix.Dup3(src, int(lf.Fd()), unix.O_CLOEXEC)
	}
	if calPinned {
		_ = cal.ReleaseFile()
	}
}

// onKeptRun reports whether dev is the file system mounted on /run.
func onKeptRun(dev uint64) bool {
	var run, root unix.Stat_t
	if unix.Stat("/run", &run) != nil || unix.Stat("/", &root) != nil {
		return false
	}
	return uint64(run.Dev) == dev && run.Dev != root.Dev
}
