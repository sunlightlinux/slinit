package process

import (
	"fmt"
	"os"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/bpfiface"
)

// ifaceCgroup is what applyIfaceFilter does to the cgroup; a test replaces
// it.
var ifaceCgroup = struct {
	attach, detachOthers func(f *bpfiface.Filter, cgroupFD int) error
	attached             func(f *bpfiface.Filter, cgroupFD int) bool
}{(*bpfiface.Filter).Attach, (*bpfiface.Filter).DetachOthers, (*bpfiface.Filter).Attached}

// applyIfaceFilter attaches restrict-network-interfaces and
// bind-network-interface to the service's cgroup, open at cgroupFD. They
// confine, as the IP filter does, so one that cannot be put in place
// fails the start, where systemd starts the service without it.
//
// A control process (a reload-command, a stop-command) gets what the
// service was started with: the names are not looked up again, as one of
// them may name another interface now or none, and the filter in place is
// the running service's too.
func applyIfaceFilter(params ExecParams, cgroupFD *os.File) error {
	usable := func() error {
		if !params.DeviceFilterOwnCgroup {
			return fmt.Errorf("network interface filter: the service has no cgroup of its own to attach it to (set slice or cgroup)")
		}
		if cgroupFD == nil {
			return fmt.Errorf("network interface filter: the service's cgroup %s could not be made or opened", params.CgroupPath)
		}
		return nil
	}
	if run := params.IfaceFilterRun; params.ControlProcess && run != nil {
		if !run.On() {
			return nil
		}
		if err := usable(); err != nil {
			return err
		}
		// Not there: the cgroup went with the service's last process,
		// and this command has a new one.
		if ifaceCgroup.attached(run, int(cgroupFD.Fd())) {
			return nil
		}
		return ifaceCgroup.attach(run, int(cgroupFD.Fd()))
	}
	var list bpfiface.List
	for _, v := range params.RestrictNetworkInterfaces {
		if err := list.Add(v); err != nil {
			return fmt.Errorf("restrict-network-interfaces: %w", err)
		}
	}
	started := func(f bpfiface.Filter) {
		if params.IfaceFilterStarted != nil {
			params.IfaceFilterStarted(&f)
		}
	}
	wanted := list.On || params.BindNetworkInterface != ""
	if wanted {
		if err := usable(); err != nil {
			return err
		}
	} else if !params.DetachIfaceFilter || cgroupFD == nil || !params.DeviceFilterOwnCgroup {
		started(bpfiface.Filter{})
		return nil
	}
	warn := func(format string, a ...any) {
		msg := fmt.Sprintf(format, a...)
		if params.Warn != nil {
			params.Warn(msg)
			return
		}
		fmt.Fprintf(os.Stderr, "slinit: %s: %s\n", params.CgroupPath, msg)
	}
	f, missing, err := bpfiface.Resolve(list, params.BindNetworkInterface)
	if err != nil {
		return fmt.Errorf("network interface filter: %w", err)
	}
	if err := ifaceCgroup.attach(&f, int(cgroupFD.Fd())); err != nil {
		return err
	}
	// What is not set (any more) is taken away best effort, as for the IP
	// filter: one that stays is only stricter.
	if params.DetachIfaceFilter {
		if err := ifaceCgroup.detachOthers(&f, int(cgroupFD.Fd())); err != nil {
			warn("removing the previous network interface filter: %v", err)
		}
	}
	if len(missing) > 0 {
		what := "is not allowed"
		if list.Deny {
			what = "is NOT denied"
		}
		warn("restrict-network-interfaces: no interface %s: one made later under that name %s until the service is started again",
			strings.Join(missing, ", "), what)
	}
	started(f)
	return nil
}
