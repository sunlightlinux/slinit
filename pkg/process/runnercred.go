package process

import (
	"os"
	"strconv"
	"syscall"
)

// DeferToRunner moves the chroot, the credentials and the working
// directory of a command that runs slinit-runner from the fork to the
// runner, and returns the runner's options for them. Applied at the fork,
// the chroot hides the runner's own binary, and the user change takes the
// privileges with which the runner narrows the bounding set and raises
// ambient capabilities.
//
// An unprivileged caller that keeps its own user has none of that to
// lose, and setgroups(2) to fail on: its credentials stay as they are.
func DeferToRunner(sys *syscall.SysProcAttr, dir *string) []string {
	var args []string
	if sys.Chroot != "" {
		args = append(args, "--chroot="+sys.Chroot)
		sys.Chroot = ""
	}
	if c := sys.Credential; c != nil && (os.Geteuid() == 0 || int(c.Uid) != os.Geteuid()) {
		args = append(args, "--run-as-uid="+strconv.FormatUint(uint64(c.Uid), 10),
			"--run-as-gid="+strconv.FormatUint(uint64(c.Gid), 10))
		groups := c.Groups
		if c.NoSetGroups {
			groups = nil
			inherited, _ := syscall.Getgroups()
			for _, g := range inherited {
				groups = append(groups, uint32(g))
			}
		}
		for _, g := range groups {
			args = append(args, "--supp-gid="+strconv.FormatUint(uint64(g), 10))
		}
		sys.Credential = nil
	}
	if *dir != "" {
		args = append(args, "--chdir="+*dir)
		*dir = ""
	}
	return args
}
