package process

import (
	"fmt"
	"os"

	"github.com/sunlightlinux/slinit/pkg/bpfbind"
)

// applyBindFilter attaches socket-bind-allow / -deny to the service's
// cgroup, open at cgroupFD. It confines, as the IP filter does, so one
// that cannot be put in place fails the start, where systemd starts the
// service unfiltered with a warning.
func applyBindFilter(params ExecParams, cgroupFD *os.File) error {
	allow, err := bpfbind.ParseList(params.SocketBindAllow)
	if err != nil {
		return err
	}
	deny, err := bpfbind.ParseList(params.SocketBindDeny)
	if err != nil {
		return err
	}
	if len(allow) == 0 && len(deny) == 0 {
		// A reload took it away: best effort, as for the IP filter.
		if cgroupFD != nil && params.DeviceFilterOwnCgroup {
			if err := bpfbind.Apply(int(cgroupFD.Fd()), nil, nil); err != nil {
				fmt.Fprintf(os.Stderr, "slinit: %s: removing the previous bind filter: %v\n", params.CgroupPath, err)
			}
		}
		return nil
	}
	if !params.DeviceFilterOwnCgroup {
		return fmt.Errorf("bind filter: the service has no cgroup of its own to attach it to (set slice or cgroup)")
	}
	if cgroupFD == nil {
		return fmt.Errorf("bind filter: the service's cgroup %s could not be made or opened", params.CgroupPath)
	}
	if err := bpfbind.Apply(int(cgroupFD.Fd()), allow, deny); err != nil {
		return fmt.Errorf("bind filter: %w", err)
	}
	return nil
}
