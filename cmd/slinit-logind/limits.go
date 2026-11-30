// Session resource limits: the properties array of CreateSession.
//
// pam_systemd, and pam_slinit.so after it, hand CreateSession the limits
// a PAM module earlier in the stack asked for (pam_set_data under
// systemd.memory_max, systemd.tasks_max, systemd.cpu_weight,
// systemd.io_weight and systemd.runtime_max_sec). systemd-logind copies
// them into the session's scope unit, and PID 1 writes them to the
// scope's cgroup and stops the scope when RuntimeMaxUSec runs out. Here
// slinit-logind is the one holding the scope, so it does both itself:
//
//	MemoryMax       t  bytes                     memory.max
//	MemoryMaxScale  u  share of RAM, of 2^32-1   memory.max
//	TasksMax        t  count                     pids.max
//	CPUWeight       t  1..10000, 0 = idle        cpu.weight, or cpu.idle=1
//	IOWeight        t  1..10000                  io.weight "default N"
//	RuntimeMaxUSec  t  microseconds              session terminated then
//
// The ranges are PID 1's (dbus-cgroup.c): MemoryMax and TasksMax at
// least 1, a weight 1..10000, CPUWeight also 0 for "idle", which systemd
// writes as cpu.idle=1 and leaves cpu.weight alone. UINT64_MAX is
// "infinity" for MemoryMax, TasksMax and RuntimeMaxUSec, and "unset" for
// the weights; either way it is what a new cgroup has already, so
// nothing is written for it and nothing is recorded. A property that is
// given twice takes its last value, as a transient unit's would.
package main

import (
	"fmt"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// The bounds of a cgroup weight, systemd's CGROUP_WEIGHT_* (and the
// kernel's for cpu.weight and io.weight).
const (
	cgroupWeightIdle = 0
	cgroupWeightMin  = 1
	cgroupWeightMax  = 10000
)

// sessionLimits is what CreateSession's properties asked of the session,
// kept in the session's record. A zero field (nil for the two where 0
// means something) was not asked for.
type sessionLimits struct {
	MemoryMax uint64 `json:"memory_max,omitempty"` // bytes
	TasksMax  uint64 `json:"tasks_max,omitempty"`
	// CPUWeight 0 is systemd's "idle".
	CPUWeight *uint64 `json:"cpu_weight,omitempty"`
	IOWeight  uint64  `json:"io_weight,omitempty"`
	// RuntimeMaxUSec 0 ends the session as soon as it has started, as
	// it stops a systemd scope.
	RuntimeMaxUSec *uint64 `json:"runtime_max_usec,omitempty"`
	// RuntimeDeadline is CLOCK_MONOTONIC, in microseconds, at which the
	// session is terminated. Monotonic so that setting the clock does not
	// move it; the record lives on /run, which is gone by the next boot,
	// so a slinit-logind restarted within the boot can arm it again.
	RuntimeDeadline uint64 `json:"runtime_deadline_monotonic_usec,omitempty"`
}

// empty reports whether nothing was asked for.
func (l sessionLimits) empty() bool {
	return l.MemoryMax == 0 && l.TasksMax == 0 && l.CPUWeight == nil &&
		l.IOWeight == 0 && l.RuntimeMaxUSec == nil
}

// physicalMemory is the RAM a MemoryMaxScale is a share of; a variable
// for the tests.
var physicalMemory = func() (uint64, error) {
	var si unix.Sysinfo_t
	if err := unix.Sysinfo(&si); err != nil {
		return 0, err
	}
	return uint64(si.Totalram) * uint64(si.Unit), nil
}

// scaleMemory is physmem * raw / UINT32_MAX, rounded down to a page, as
// systemd's physical_memory_scale computes it, without overflowing on
// the way.
func scaleMemory(physmem uint64, raw uint32) uint64 {
	if raw == 0 {
		return 0
	}
	if raw == math.MaxUint32 {
		return physmem
	}
	page := uint64(os.Getpagesize())
	hi, lo := bits.Mul64(physmem/page, uint64(raw))
	pages, _ := bits.Div64(hi, lo, math.MaxUint32) // hi < divisor: raw < 2^32
	return pages * page
}

// invalidArgs is the error a bad properties array gets. pam_slinit.so
// retries without the properties on it, so the login goes on.
func invalidArgs(format string, a ...any) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs",
		[]any{fmt.Sprintf(format, a...)})
}

// parseSessionLimits checks CreateSession's properties and returns the
// limits they ask for. Every property is checked before anything is
// made: an unknown name, a value of the wrong type or out of range
// refuses the whole call, as PID 1 refuses a transient scope whose
// properties it cannot set. Accepting a name it does nothing with would
// tell the caller a limit holds that does not.
func parseSessionLimits(props []Property) (sessionLimits, *dbus.Error) {
	var l sessionLimits
	for _, p := range props {
		want := "t"
		if p.Name == "MemoryMaxScale" {
			want = "u"
		}
		switch p.Name {
		case "MemoryMax", "MemoryMaxScale", "TasksMax", "CPUWeight", "IOWeight", "RuntimeMaxUSec":
		default:
			return sessionLimits{}, invalidArgs("Cannot set property %s, or unknown property.", p.Name)
		}
		if got := p.Value.Signature().String(); got != want {
			return sessionLimits{}, invalidArgs("Property %s has type %q, expected %q.", p.Name, got, want)
		}
		outOfRange := invalidArgs("Value specified in %s is out of range", p.Name)
		if p.Name == "MemoryMaxScale" {
			mem, err := physicalMemory()
			if err != nil {
				return sessionLimits{}, invalidArgs("%s: cannot read the size of memory: %v", p.Name, err)
			}
			v := scaleMemory(mem, p.Value.Value().(uint32))
			if v < 1 || v == math.MaxUint64 {
				return sessionLimits{}, outOfRange
			}
			l.MemoryMax = v
			continue
		}
		v := p.Value.Value().(uint64)
		switch p.Name {
		case "MemoryMax", "TasksMax":
			if v < 1 {
				return sessionLimits{}, outOfRange
			}
			if v == math.MaxUint64 {
				v = 0 // infinity: what the cgroup has already
			}
			if p.Name == "MemoryMax" {
				l.MemoryMax = v
			} else {
				l.TasksMax = v
			}
		case "CPUWeight":
			switch {
			case v == math.MaxUint64:
				l.CPUWeight = nil
			case v == cgroupWeightIdle || (v >= cgroupWeightMin && v <= cgroupWeightMax):
				l.CPUWeight = &v
			default:
				return sessionLimits{}, outOfRange
			}
		case "IOWeight":
			switch {
			case v == math.MaxUint64:
				l.IOWeight = 0
			case v >= cgroupWeightMin && v <= cgroupWeightMax:
				l.IOWeight = v
			default:
				return sessionLimits{}, outOfRange
			}
		case "RuntimeMaxUSec":
			if v == math.MaxUint64 {
				l.RuntimeMaxUSec = nil
			} else {
				l.RuntimeMaxUSec = &v
			}
		}
	}
	return l, nil
}

// cgroupSettings is what the limits write into the session's scope, in
// the form pkg/process writes a service's cgroup settings.
func (l sessionLimits) cgroupSettings() []process.CgroupSetting {
	var s []process.CgroupSetting
	if l.MemoryMax != 0 {
		s = append(s, process.CgroupSetting{File: "memory.max", Value: strconv.FormatUint(l.MemoryMax, 10)})
	}
	if l.TasksMax != 0 {
		s = append(s, process.CgroupSetting{File: "pids.max", Value: strconv.FormatUint(l.TasksMax, 10)})
	}
	if l.CPUWeight != nil {
		if *l.CPUWeight == cgroupWeightIdle {
			s = append(s, process.CgroupSetting{File: "cpu.idle", Value: "1"})
		} else {
			s = append(s, process.CgroupSetting{File: "cpu.weight", Value: strconv.FormatUint(*l.CPUWeight, 10)})
		}
	}
	if l.IOWeight != 0 {
		s = append(s, process.CgroupSetting{File: "io.weight", Value: "default " + strconv.FormatUint(l.IOWeight, 10)})
	}
	return s
}

// writeCgroupSettings writes settings into a cgroup, enabling their
// controllers in the parent's cgroup.subtree_control first; a variable
// for the tests, which cannot write /sys/fs/cgroup.
var writeCgroupSettings = process.ApplyCgroupSettings

// applySessionLimits writes the limits into the session's freshly made,
// still empty scope, each on its own, and returns the ones that could
// not be written. As systemd's PID 1 applies a scope's attributes
// (set_attribute_and_warn): a limit the kernel will not take is logged
// and the others still hold, RuntimeMaxUSec included, which needs no
// cgroup at all. Refusing the session instead lost every limit: pam_slinit
// opens it again without any (and pam_systemd fails the login).
//
// IOWeight also goes to io.bfq.weight, scaled, as systemd's
// set_io_weight() writes it: io.weight is the iocost controller's, which
// does nothing until io.cost.qos enables it, and BFQ reads only its own
// file. A missing io.bfq.weight (no BFQ) is not a failure.
func applySessionLimits(scope string, l sessionLimits) []error {
	var failed []error
	for _, s := range l.cgroupSettings() {
		if err := writeCgroupSettings(scope, []process.CgroupSetting{s}); err != nil {
			failed = append(failed, err)
		}
	}
	if l.IOWeight != 0 {
		_ = os.WriteFile(filepath.Join(scope, "io.bfq.weight"),
			[]byte(strconv.FormatUint(process.BFQWeight(l.IOWeight), 10)), 0o200)
	}
	return failed
}

// monotonicUSec is CLOCK_MONOTONIC in microseconds; a variable for the
// tests.
var monotonicUSec = func() uint64 {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	return uint64(ts.Sec)*1e6 + uint64(ts.Nsec)/1e3
}

// runtimeDeadline is when a session asked to last at most max
// microseconds from now ends, saturating rather than wrapping.
func runtimeDeadline(now, max uint64) uint64 {
	if max > math.MaxUint64-now {
		return math.MaxUint64
	}
	return now + max
}

// armRuntimeMax terminates the session at deadline (CLOCK_MONOTONIC,
// microseconds), as PID 1 stops a scope whose RuntimeMaxSec= has run
// out. endSession disarms it (stopRuntimeMax); a session ended any other
// way leaves nothing armed.
func (m *manager) armRuntimeMax(id string, deadline uint64) {
	var d time.Duration
	if now := monotonicUSec(); deadline > now {
		left := deadline - now
		if left > uint64(math.MaxInt64/int64(time.Microsecond)) {
			d = math.MaxInt64
		} else {
			d = time.Duration(left) * time.Microsecond
		}
	}
	// Held across AfterFunc so that a timer firing at once finds itself
	// in the map: it takes the lock before looking.
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if m.runtimeTimers == nil {
		m.runtimeTimers = make(map[string]*time.Timer)
	}
	if old := m.runtimeTimers[id]; old != nil {
		old.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(d, func() {
		// t is read under the lock it was written under.
		m.runtimeMu.Lock()
		mine := m.runtimeTimers[id] == t
		if mine {
			delete(m.runtimeTimers, id)
		}
		m.runtimeMu.Unlock()
		if mine { // not disarmed or replaced meanwhile
			m.runtimeMaxReached(id)
		}
	})
	m.runtimeTimers[id] = t
}

// runtimeMaxReached terminates a session whose runtime limit ran out.
func (m *manager) runtimeMaxReached(id string) {
	fmt.Fprintf(os.Stderr, "slinit-logind: session %s reached its runtime limit (RuntimeMaxUSec), terminating it\n", id)
	_ = m.terminateSession(id)
	runtimeMaxDone(id)
}

// runtimeMaxDone is called once a runtime limit has been enforced; the
// tests wait on it, since the session's record goes before endSession
// has finished, and a test that restored its globals then raced with it.
var runtimeMaxDone = func(string) {}

// stopRuntimeMax disarms the session's runtime limit, if it has one.
func (m *manager) stopRuntimeMax(id string) {
	m.runtimeMu.Lock()
	defer m.runtimeMu.Unlock()
	if t := m.runtimeTimers[id]; t != nil {
		t.Stop()
		delete(m.runtimeTimers, id)
	}
}
