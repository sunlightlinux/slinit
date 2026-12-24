package process

import (
	"os"
	"testing"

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
