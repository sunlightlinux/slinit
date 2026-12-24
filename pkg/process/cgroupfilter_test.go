package process

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/bpfdev"
	"github.com/sunlightlinux/slinit/pkg/bpfiface"
)

// Taking away a filter a reload removed is best effort: with no cgroup
// to open (or bpf(2) refused) the start goes on, as a filter left there
// is only stricter.
func TestFilterDetachIsBestEffort(t *testing.T) {
	p := ExecParams{CgroupPath: "/nonexistent/cg", DeviceFilterOwnCgroup: true, DetachDeviceFilter: true, DetachIPFilter: true}
	if err := applyDeviceFilter(p, nil); err != nil {
		t.Errorf("device detach: %v", err)
	}
	if err := applyIPFilter(p, nil); err != nil {
		t.Errorf("ip detach: %v", err)
	}
	// A filter to attach with no cgroup still fails the start.
	p.DevicePolicy = "strict"
	if err := applyDeviceFilter(p, nil); err == nil {
		t.Error("a strict filter with no cgroup did not fail")
	}
	p.IPAddressDeny = []string{"any"}
	if err := applyIPFilter(p, nil); err == nil {
		t.Error("an ip filter with no cgroup did not fail")
	}
}

// The network interface filters confine: with no cgroup to put them on
// the start fails. One a reload took away does not fail it.
func TestIfaceFilterNeedsItsCgroup(t *testing.T) {
	own := ExecParams{CgroupPath: "/nonexistent/cg", DeviceFilterOwnCgroup: true}
	for name, set := range map[string]func(*ExecParams){
		"restrict": func(p *ExecParams) { p.RestrictNetworkInterfaces = []string{"lo"} },
		"bind":     func(p *ExecParams) { p.BindNetworkInterface = "lo" },
	} {
		p := own
		set(&p)
		if err := applyIfaceFilter(p, nil); err == nil {
			t.Errorf("%s with no cgroup did not fail", name)
		}
		if !hasCgroupFilter(p) {
			t.Errorf("%s is not seen as a cgroup filter", name)
		}
		p.DeviceFilterOwnCgroup = false
		if err := applyIfaceFilter(p, nil); err == nil {
			t.Errorf("%s on a shared cgroup did not fail", name)
		}
	}
	own.DetachIfaceFilter = true
	if err := applyIfaceFilter(own, nil); err != nil {
		t.Errorf("detach: %v", err)
	}
	if hasCgroupFilter(own) {
		t.Error("a filter seen where there is none")
	}
}

// A command run beside the service has the filter the service was started
// with: the names are not looked up again (the interface may be gone, or
// the name another's), the filter in place is left alone, and a cgroup made
// anew for the command gets the same one.
func TestIfaceFilterOfControlProcess(t *testing.T) {
	was := ifaceCgroup
	defer func() { ifaceCgroup = was }()
	var attached []*bpfiface.Filter
	on := false
	ifaceCgroup.attach = func(f *bpfiface.Filter, _ int) error { attached = append(attached, f); on = f.On(); return nil }
	ifaceCgroup.detachOthers = func(*bpfiface.Filter, int) error { t.Error("detached"); return nil }
	ifaceCgroup.attached = func(*bpfiface.Filter, int) bool { return on }

	var run *bpfiface.Filter
	p := ExecParams{CgroupPath: "/x", DeviceFilterOwnCgroup: true, RestrictNetworkInterfaces: []string{"~lo"}, BindNetworkInterface: "lo",
		IfaceFilterStarted: func(f *bpfiface.Filter) { run = f }}
	if err := applyIfaceFilter(p, os.Stdin); err != nil || run == nil || !run.On() || len(attached) != 1 {
		t.Fatalf("start: %v, run %+v, attached %v", err, run, attached)
	}
	// The interface is gone by now.
	p.ControlProcess, p.IfaceFilterRun = true, run
	p.RestrictNetworkInterfaces, p.BindNetworkInterface = []string{"~slinit-none0"}, "slinit-none0"
	if err := applyIfaceFilter(p, os.Stdin); err != nil || len(attached) != 1 {
		t.Errorf("a command in the service's cgroup: %v, attached %d times", err, len(attached))
	}
	on = false // the cgroup is a new one
	if err := applyIfaceFilter(p, os.Stdin); err != nil || len(attached) != 2 || attached[1] != run {
		t.Errorf("a command in a new cgroup: %v, attached %v, want %v", err, attached, run)
	}
	// Set on a running service that was started without: at its next start.
	p.IfaceFilterRun = &bpfiface.Filter{}
	if err := applyIfaceFilter(p, os.Stdin); err != nil || len(attached) != 2 {
		t.Errorf("a setting newer than the run: %v, attached %d times", err, len(attached))
	}
	// A start without the setting says so, for the commands after it.
	run = nil
	if err := applyIfaceFilter(ExecParams{IfaceFilterStarted: p.IfaceFilterStarted}, nil); err != nil || run == nil || run.On() {
		t.Errorf("a start without: %v, run %+v", err, run)
	}
}

// The same for the device filter while its settings are the start's: a node
// that went since is still allowed, and one that is no device now does not
// keep the command from running. Settings changed since are applied, with
// the devices of the entries that were there before.
func TestDeviceFilterOfControlProcess(t *testing.T) {
	was, wasEnv := deviceCgroup, deviceEnv
	defer func() { deviceCgroup, deviceEnv = was, wasEnv }()
	attached, detached, on := 0, 0, false
	var prog []bpfdev.Insn
	deviceCgroup.attach = func(_ int, p []bpfdev.Insn) error { attached++; on, prog = true, p; return nil }
	deviceCgroup.detach = func(int) error { detached++; on = false; return nil }
	deviceCgroup.attached = func(int) (bool, error) { return on, nil }
	nodes := map[string]uint32{"/dev/a": 1, "/dev/b": 2, "/dev/c": 3, "/dev/bad": 0}
	deviceEnv.Stat = func(p string) (bool, uint32, uint32, bool, error) {
		n, ok := nodes[p]
		if ok && n == 0 {
			return false, 0, 0, false, errors.New("not a device node")
		}
		return true, 10, n, ok, nil
	}
	rule := func(minor int64) bpfdev.Rule {
		return bpfdev.Rule{Type: 'c', Major: 10, Minor: minor, Access: bpfdev.AccRead}
	}
	is := func(what string, err error, times int, minors ...int64) {
		t.Helper()
		var rules []bpfdev.Rule
		for _, m := range minors {
			rules = append(rules, rule(m))
		}
		if err != nil || attached != times || !slices.Equal(prog, bpfdev.Program(rules)) {
			t.Errorf("%s: %v, attached %d times, want %d, with %v: %v", what, err, attached, times, minors, prog)
		}
	}

	var run *DeviceFilter
	p := ExecParams{CgroupPath: "/x", DeviceFilterOwnCgroup: true, DevicePolicy: "strict",
		DeviceAllow:       []string{"/dev/a r", "/dev/b r", "/dev/none r"},
		DeviceFilterBuilt: func(f *DeviceFilter) { run = f }}
	is("start", applyDeviceFilter(p, os.Stdin), 1, 1, 2)
	command := func() error {
		p.ControlProcess, p.DeviceFilterRun = true, run
		return applyDeviceFilter(p, os.Stdin)
	}

	// One node gone, the others no devices any more.
	delete(nodes, "/dev/a")
	nodes["/dev/b"], nodes["/dev/none"] = 0, 0
	p.DeviceAllow = slices.Clone(p.DeviceAllow) // as a reload of an unchanged description
	is("the same settings", command(), 1, 1, 2)
	on = false // the cgroup is a new one
	is("the same settings, a new cgroup", command(), 2, 1, 2)

	p.DeviceAllow = append(p.DeviceAllow, "/dev/c r")
	is("an entry added", command(), 3, 1, 2, 3)
	is("no further change", command(), 3, 1, 2, 3)
	p.DeviceAllow = []string{"/dev/b r", "/dev/c r"}
	is("an entry removed", command(), 4, 2, 3)
	p.DeviceAllow = []string{"/dev/a r", "/dev/c r"}
	is("a new entry with no node", command(), 5, 3)
	p.DeviceAllow = []string{"/dev/bad r"}
	var kept error
	p.DeviceFilterKept = func(err error) { kept = err }
	is("a new entry that is no device", command(), 5, 3)
	if kept == nil || !strings.Contains(kept.Error(), "not a device node") {
		t.Errorf("a new entry that is no device: the reason given is %v", kept)
	}
	on = false
	is("a new entry that is no device, a new cgroup", command(), 6, 3)
	if !slices.Equal(run.Allow, []string{"/dev/a r", "/dev/c r"}) {
		t.Errorf("the run's filter is now taken for that of %v", run.Allow)
	}
	p.ControlProcess = false
	if err := applyDeviceFilter(p, os.Stdin); err == nil {
		t.Error("a start with an entry that is no device went on")
	}
	// Taken away: as ApplyProcessAttrs has it.
	p.DevicePolicy, p.DeviceAllow, p.DetachDeviceFilter = "", nil, true
	if err := command(); err != nil || detached != 1 || run.On {
		t.Errorf("the filter taken away: %v, detached %d times, run %+v", err, detached, run)
	}
	if err := command(); err != nil || detached != 1 {
		t.Errorf("no filter, no change: %v, detached %d times", err, detached)
	}
	p.DevicePolicy, p.DeviceAllow, p.DetachDeviceFilter = "strict", []string{"/dev/c r"}, false
	is("a filter where there was none", command(), 7, 3)

	// A start looks everything up anew.
	nodes["/dev/c"] = 7
	p.ControlProcess, p.DeviceFilterRun = false, run
	is("the next start", applyDeviceFilter(p, os.Stdin), 8, 7)
	delete(nodes, "/dev/c")
	p.DevicePolicy, p.DeviceAllow, p.DeviceFilterRun = "strict", []string{"/dev/b r", "/dev/c r"}, run
	nodes["/dev/b"] = 2
	is("a start with a node gone", applyDeviceFilter(p, os.Stdin), 9, 2)
}
