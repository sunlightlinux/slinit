package process

import (
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// RLIMIT_STACK is the one thing set on a process from outside that its
// execve takes back: the kernel copies the limit when the call begins and
// stores the copy once the new program is loaded (finalize_exec), which
// comes after it has closed the close-on-exec descriptors, the moment the
// fork returns here. The copy also decides how the program's memory is
// laid out. So the limit belongs to whoever makes the last execve:
// slinit-runner, or slinit-inetd for an instance (runnerRlimit). What
// follows is for a limit that has to come from outside all the same.

// stackLimitChecks are the moments after the first attempt at which
// keepStackLimit looks whether the execve took the limit back.
var stackLimitChecks = []time.Duration{time.Millisecond, 10 * time.Millisecond, 100 * time.Millisecond, time.Second}

// keepStackLimit is for a service started without slinit-runner. It is
// called before applyRlimits; the function it returns, called after,
// watches for the old limit to come back and sets the new one again,
// without holding the start up. The program is laid out for the old limit,
// which is warned about. A limit the program set itself stays, unless it
// is the old one and set before this has seen the execve take ours back.
func keepStackLimit(pid int, params ExecParams) func() {
	for _, rl := range params.Rlimits {
		if rl.Resource != unix.RLIMIT_STACK {
			continue
		}
		var born unix.Rlimit
		want := unix.Rlimit{Cur: rl.Soft, Max: rl.Hard}
		if unix.Prlimit(pid, rl.Resource, nil, &born) != nil || born == want {
			break
		}
		warn := params.Warn
		if warn == nil {
			warn = func(string) {}
		}
		return func() {
			warn("slinit-runner not found: rlimit-stack is set only after the program has started")
			// The pid may be another process's by the time of a check.
			pidfd, err := unix.PidfdOpen(pid, 0)
			if err != nil {
				return
			}
			crashguard.Go("process.keepStackLimit", func() {
				defer unix.Close(pidfd)
				for _, d := range stackLimitChecks {
					time.Sleep(d)
					if unix.PidfdSendSignal(pidfd, 0, nil, 0) != nil {
						return
					}
					var cur unix.Rlimit
					if unix.Prlimit(pid, unix.RLIMIT_STACK, nil, &cur) == nil && cur == born {
						_ = unix.Prlimit(pid, unix.RLIMIT_STACK, &want, nil)
						return // the execve is over: from now on it is the program's
					}
				}
			})
		}
	}
	return func() {}
}

// waitForGoProgram waits until pid, which was just started as slinit-runner
// or slinit-inetd, is past its execve: the Go runtime then starts a second
// thread. Not longer than the 100 ms that no start of theirs takes.
func waitForGoProgram(pid int) {
	dir := "/proc/" + strconv.Itoa(pid) + "/task"
	for end := time.Now().Add(100 * time.Millisecond); time.Now().Before(end); time.Sleep(200 * time.Microsecond) {
		if tasks, err := os.ReadDir(dir); err != nil || len(tasks) > 1 {
			return
		}
	}
}
