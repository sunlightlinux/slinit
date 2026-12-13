package shutdown

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// ownProcessGroup puts a hook or tool PID 1 runs in a process group of
// its own, and, for a command with a context, makes the context's end
// kill that whole group.
//
// PID 1 is a session and group leader (setsid at start), so a child left
// in its group shares it: a hook or sleep tool that ran `kill 0`, or the
// common `trap 'kill 0' EXIT`, sent SIGTERM to the group, PID 1
// included, and PID 1 takes SIGTERM as a request to reboot (halt in a
// container). And exec.CommandContext kills only the direct child, so a
// sleep tool that outran its time left the children it started running,
// free to write /sys/power/state after PID 1 had reported the sleep
// failed. systemd and elogind run these in a helper's group, never
// init's. The interactive recovery shell is not given one: it needs the
// terminal's foreground group.
func ownProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if cmd.Cancel != nil { // set by exec.CommandContext
		cmd.Cancel = func() error {
			// Called by os/exec on its own goroutine: a panic here is PID 1's.
			defer crashguard.Guard("shutdown.ownProcessGroup cancel")
			err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if err == syscall.ESRCH {
				return os.ErrProcessDone
			}
			return err
		}
	}
}
