package process

import (
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/sunlightlinux/slinit/pkg/bpfdev"
	"golang.org/x/sys/unix"
)

// deviceEnv is what bpfdev.Resolve reads at start time: the nodes the
// entries name, and /proc/devices.
var deviceEnv = bpfdev.Env{
	Stat: func(p string) (bool, uint32, uint32, bool, error) {
		var st unix.Stat_t
		if err := unix.Stat(p, &st); err != nil {
			if err == unix.ENOENT {
				return false, 0, 0, false, nil
			}
			return false, 0, 0, false, err
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFCHR, unix.S_IFBLK:
		default:
			return false, 0, 0, false, fmt.Errorf("not a device node")
		}
		return st.Mode&unix.S_IFMT == unix.S_IFCHR, unix.Major(st.Rdev), unix.Minor(st.Rdev), true, nil
	},
	ProcDevices: func() (io.ReadCloser, error) { return os.Open("/proc/devices") },
}

// DeviceFilter is what device-policy and device-allow, as Policy and Allow
// had them, came to when the service's filter was last built: Rules, and
// in Found the devices each entry named then. Not On: no filter.
type DeviceFilter struct {
	Policy string
	Allow  []string
	On     bool
	Rules  []bpfdev.Rule
	Found  map[bpfdev.Allow][]bpfdev.Rule
}

// deviceCgroup is what applyDeviceFilter does to the cgroup; a test
// replaces it.
var deviceCgroup = struct {
	attach   func(cgroupFD int, p []bpfdev.Insn) error
	detach   func(cgroupFD int) error
	attached func(cgroupFD int) (bool, error)
}{bpfdev.Attach, bpfdev.Detach, bpfdev.Attached}

// applyDeviceFilter resolves device-policy / device-allow and attaches
// the filter to the service's cgroup, open at cgroupFD.
//
// A control process (a reload-command, a stop-command) gets the filter the
// service was started with while the settings are the same. Resolved again,
// an entry whose node is gone allowed nothing any more, to the running
// service either, and one that is no device now kept the command from
// running. Settings changed since are applied, to the service too, and an
// entry that was there before and names nothing now keeps its devices. If
// they cannot be (a new entry names something that is no device), the command
// runs with the filter the service has, and DeviceFilterKept is told why:
// without its stop-command the service was stopped by the signal alone.
func applyDeviceFilter(params ExecParams, cgroupFD *os.File) error {
	run := params.DeviceFilterRun
	if !params.ControlProcess {
		run = nil
	}
	if run != nil && run.Policy == params.DevicePolicy && slices.Equal(run.Allow, params.DeviceAllow) {
		return keepDeviceFilter(params, run, cgroupFD)
	}
	err := buildDeviceFilter(params, run, cgroupFD)
	if err == nil || run == nil {
		return err
	}
	if params.DeviceFilterKept != nil {
		params.DeviceFilterKept(err)
	}
	return keepDeviceFilter(params, run, cgroupFD)
}

// keepDeviceFilter has a control process run with the filter run, which the
// service has.
func keepDeviceFilter(params ExecParams, run *DeviceFilter, cgroupFD *os.File) error {
	if !run.On {
		return nil
	}
	if !params.DeviceFilterOwnCgroup || cgroupFD == nil {
		return fmt.Errorf("device filter: the service's cgroup %s could not be made or opened", params.CgroupPath)
	}
	// Not there: the cgroup went with the service's last process,
	// and this command has a new one.
	if ok, err := deviceCgroup.attached(int(cgroupFD.Fd())); ok && err == nil {
		return nil
	}
	if err := deviceCgroup.attach(int(cgroupFD.Fd()), bpfdev.Program(run.Rules)); err != nil {
		return fmt.Errorf("device filter: %w", err)
	}
	return nil
}

// buildDeviceFilter resolves the settings and attaches what they come to.
// run is the filter the service has, for a control process; or nil.
func buildDeviceFilter(params ExecParams, run *DeviceFilter, cgroupFD *os.File) error {
	built := func(f DeviceFilter) {
		if params.DeviceFilterBuilt != nil {
			f.Policy, f.Allow = params.DevicePolicy, params.DeviceAllow
			params.DeviceFilterBuilt(&f)
		}
	}
	if params.DevicePolicy == "" && len(params.DeviceAllow) == 0 && !params.DetachDeviceFilter {
		built(DeviceFilter{})
		return nil
	}
	policy := bpfdev.PolicyAuto
	if params.DevicePolicy != "" {
		p, err := bpfdev.ParsePolicy(params.DevicePolicy)
		if err != nil {
			return err
		}
		policy = p
	}
	allows := make([]bpfdev.Allow, 0, len(params.DeviceAllow))
	for _, s := range params.DeviceAllow {
		a, err := bpfdev.ParseAllow(s)
		if err != nil {
			return err
		}
		allows = append(allows, a)
	}
	env := deviceEnv
	env.Found = map[bpfdev.Allow][]bpfdev.Rule{}
	if run != nil {
		env.Was = run.Found
	}
	rules, filter, notes, err := bpfdev.Resolve(policy, allows, env)
	if err != nil {
		return err
	}
	for _, n := range notes {
		fmt.Fprintf(os.Stderr, "slinit: %s\n", n)
	}
	if !params.DeviceFilterOwnCgroup {
		if !filter {
			built(DeviceFilter{})
			return nil
		}
		return fmt.Errorf("device filter: the service has no cgroup of its own to attach it to (set slice or cgroup)")
	}
	if !filter {
		// None now (a reload took it away): one an earlier start
		// attached to a cgroup that outlived the stop goes. Best
		// effort: a filter left there is only stricter, and failing
		// the start for it would keep a service down after its filter
		// was removed because bpf(2) is not available (why it was).
		if cgroupFD != nil {
			if err := deviceCgroup.detach(int(cgroupFD.Fd())); err != nil {
				fmt.Fprintf(os.Stderr, "slinit: %s: removing the previous device filter: %v\n", params.CgroupPath, err)
			}
		}
		built(DeviceFilter{})
		return nil
	}
	if cgroupFD == nil {
		return fmt.Errorf("device filter: the service's cgroup %s could not be made or opened", params.CgroupPath)
	}
	if err := deviceCgroup.attach(int(cgroupFD.Fd()), bpfdev.Program(rules)); err != nil {
		return fmt.Errorf("device filter: %w", err)
	}
	built(DeviceFilter{On: true, Rules: rules, Found: env.Found})
	return nil
}
