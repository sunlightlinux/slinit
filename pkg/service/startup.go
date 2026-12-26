package service

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// startup-cpu-weight, startup-io-weight, startup-memory-high/low/max,
// startup-swap-max and startup-allowed-cpus/-memory-nodes are systemd's
// StartupCPUWeight= & co.: values that
// hold while the system boots (until the boot service reaches STARTED)
// and again once a shutdown begins, the service's cgroup-* value — or
// the kernel's default when it has none — the rest of the time.
// systemd applies them in MANAGER_STARTING and MANAGER_STOPPING.
//
// As systemd's manager_invalidate_startup_units, only the weights and
// cpuset.cpus are changed in a running service's cgroup when the boot ends and when a
// shutdown begins. The memory values are written only when a service
// starts: lowering memory.max under a running service makes the kernel
// reclaim and then OOM-kill inside it, from PID 1, and memory.high
// reclaims synchronously on the write.
//
// Only a cgroup of the service's own is touched: a service in the
// default cgroup would retune everyone in it.

func (sr *ServiceRecord) SetStartupCgroupSettings(s []process.CgroupSetting) {
	sr.startupCgroupSettings = s
}

// StartupCgroupSettings reports the startup-* values.
func (sr *ServiceRecord) StartupCgroupSettings() []process.CgroupSetting {
	return sr.startupCgroupSettings
}

// inStartupPhase reports whether startup-* values hold now: the boot
// service has not reached STARTED yet, or a shutdown has begun. With no
// boot service (a test) there is no boot to wait for.
func (ss *ServiceSet) inStartupPhase() bool {
	if ss.IsShuttingDown() {
		return true
	}
	return ss.bootServiceName != "" && !ss.bootDone.Load()
}

// WhenBooted runs fn, on a goroutine of its own, once the boot is over:
// the boot service reached STARTED or failed. At once if it is already,
// or if there is no boot service. For what must not be decided before the
// file systems the boot mounts are there.
//
// After bootWaitMax in any case: a boot service with waits-for on one with
// manual = yes, which is what enabling a service only a timer or a path
// starts makes, waits for it for good, and its boot is never over.
func (ss *ServiceSet) WhenBooted(fn func()) {
	if ss != nil && ss.bootServiceName != "" {
		ss.bootWaitMu.Lock()
		defer ss.bootWaitMu.Unlock()
		if !ss.bootDone.Load() {
			if len(ss.bootWait) == 0 {
				limit := bootWaitMax.Load()
				crashguard.AfterFunc("service.WhenBooted timer", limit, func() {
					ss.bootWaitMu.Lock()
					defer ss.bootWaitMu.Unlock()
					if len(ss.bootWait) > 0 && ss.logger != nil {
						ss.logger.Info("The boot is not over after %v: what waited for its file systems (the records of timers, the pins) goes on without them. The pins are looked for once more when it is over", limit)
					}
					ss.runBootWaitLocked()
				})
			}
			ss.bootWait = append(ss.bootWait, fn)
			return
		}
	}
	crashguard.Go("service.WhenBooted", fn)
}

// AfterBoot is WhenBooted without the limit: where the boot is never over,
// fn does not run.
func (ss *ServiceSet) AfterBoot(fn func()) {
	ss.bootWaitMu.Lock()
	defer ss.bootWaitMu.Unlock()
	if ss.bootServiceName != "" && !ss.bootDone.Load() {
		ss.afterBoot = append(ss.afterBoot, fn)
		return
	}
	crashguard.Go("service.AfterBoot", fn)
}

// bootOver marks the boot over and runs what WhenBooted and AfterBoot held.
func (ss *ServiceSet) bootOver() {
	ss.bootWaitMu.Lock()
	defer ss.bootWaitMu.Unlock()
	ss.bootDone.Store(true)
	ss.runBootWaitLocked()
	for _, fn := range ss.afterBoot {
		crashguard.Go("service.AfterBoot", fn)
	}
	ss.afterBoot = nil
}

// bootWaitMax is more than a mount takes in a boot that goes on at all
// (systemd gives a unit 90 seconds). Atomic for the tests.
var bootWaitMax atomicDuration

func init() { bootWaitMax.Store(2 * time.Minute) }

// runBootWaitLocked runs what WhenBooted held. Caller holds bootWaitMu.
func (ss *ServiceSet) runBootWaitLocked() {
	for _, fn := range ss.bootWait {
		crashguard.Go("service.WhenBooted", fn)
	}
	ss.bootWait = nil
}

// retunable are the knobs changed in a running cgroup: the weights and
// cpuset.cpus (systemd's CGROUP_MASK_CPU|IO|CPUSET). Not cpuset.mems,
// which systemd retunes too: the write migrates the service's memory to
// the new nodes and blocks the writer, PID 1, until it is moved; it is
// written when a service starts, as the memory values are.
var retunable = map[string]bool{"cpu.weight": true, "io.weight": true, "cpuset.cpus": true}

// ApplyStartCgroups gives the start of the service's main process (or
// its start command) the cgroup values spawnCgroupSettings picks. Only
// a start: a stop-command or reload-command runs while the main process
// is still in the cgroup, and a startup memory.max written under it
// would be an OOM kill (systemd's ExecStop=/ExecReload= apply no cgroup
// values either). Those have what ApplyProcessAttrs gives
// (controlCgroupSettings).
func (sr *ServiceRecord) ApplyStartCgroups(params *process.ExecParams) {
	settings := sr.spawnCgroupSettings()
	params.CgroupSettings = sr.withLiftedCgroups(settings)
	sr.applySliceSettings(params)
	if cg := sr.OwnCgroupPath(); cg != "" {
		params.CgroupWriting = func() {
			sr.services.cgroupWrites++
			// A copy: a retune changes the values in it.
			sr.setCgroupWritten(slices.Clone(settings), cg, sr.services.cgroupWrites)
		}
	}
}

// controlCgroupSettings are the cgroup values the launch of a stop-command
// or a reload-command writes: none into the cgroup the start wrote. It
// holds the values of the run, and those slinitctl set-property changed
// since, which last until the next start; written again, the description's
// undid that, and one a reload had lowered below what the service uses was
// an OOM kill. A cgroup that is gone (a scripted service without a process
// left) is made again, with the limits; so is one another service's stop
// removed and its start made again (cgroupRemoved). Without a run
// (runCgroup), what was written is an earlier one's.
func (sr *ServiceRecord) controlCgroupSettings() []process.CgroupSetting {
	if cg := sr.OwnCgroupPath(); sr.runCgroup.Load() != nil && cg != "" && cg == sr.cgroupWrittenIn && len(sr.cgroupSettings) > 0 {
		if _, err := os.Stat(cg); err == nil {
			return nil
		}
	}
	return sr.cgroupSettings
}

// spawnCgroupSettings are the cgroup values a start writes: the
// service's own, then, in the startup phase, the startup-* ones over
// them. Outside it, a startup weight the service sets no cgroup-* value
// for is written with the kernel default: that enables the controller,
// as systemd enables one for any value a unit has, for the weight a
// shutdown retunes to.
func (sr *ServiceRecord) spawnCgroupSettings() []process.CgroupSetting {
	if len(sr.startupCgroupSettings) == 0 || sr.OwnCgroupPath() == "" {
		return sr.cgroupSettings
	}
	out := make([]process.CgroupSetting, 0, len(sr.cgroupSettings)+len(sr.startupCgroupSettings))
	out = append(out, sr.cgroupSettings...)
	if sr.services.inStartupPhase() {
		sr.startupWritten = sr.startupWritten[:0]
		for _, s := range sr.startupCgroupSettings {
			if retunable[s.File] {
				sr.startupWritten = append(sr.startupWritten, s)
			}
		}
		return append(out, sr.startupCgroupSettings...)
	}
	for _, s := range sr.startupCgroupSettings {
		if !retunable[s.File] || sr.hasSteadySetting(s.File) {
			continue
		}
		if v := sr.steadyValue(s.File); v != "" {
			out = append(out, process.CgroupSetting{File: s.File, Value: v})
		}
	}
	return out
}

// hasSteadySetting reports a cgroup-* value of the service's for file.
func (sr *ServiceRecord) hasSteadySetting(file string) bool {
	for _, cs := range sr.cgroupSettings {
		if cs.File == file && cs.Device == "" {
			return true
		}
	}
	return false
}

// steadyDefaults are the kernel's values for the knobs startup-* set,
// written back when the service sets no cgroup-* value of its own (as
// systemd falls back to CGROUP_WEIGHT_DEFAULT and "max").
var steadyDefaults = map[string]string{
	// An empty cpuset is the parent's (systemd lifts the startup
	// restriction); written as a line, as systemd writes it.
	"cpuset.cpus":     "\n",
	"cpuset.mems":     "\n",
	"cpu.weight":      "100",
	"io.weight":       "default 100",
	"memory.high":     "max",
	"memory.low":      "0",
	"memory.max":      "max",
	"memory.swap.max": "max",
}

// steadyValue is what file holds outside the startup phase: the
// service's last cgroup-* value for it, or the kernel's default. A
// cpuset partition keeps its startup CPUs without a cgroup-cpuset-cpus
// to go to: an empty cpuset.cpus would make the partition invalid. A
// service with cpu.idle has no weight then: writing one would end cpu.idle.
func (sr *ServiceRecord) steadyValue(file string) string {
	v, ok := steadyDefaults[file]
	if file == "cpuset.cpus" && sr.hasSteadySetting("cpuset.cpus.partition") || file == "cpu.weight" && sr.steadyIdle() {
		ok = false
	}
	for _, cs := range sr.cgroupSettings {
		if cs.File == file && cs.Device == "" {
			v, ok = cs.Value, true
		}
	}
	if !ok {
		return ""
	}
	return v
}

// steadyIdle reports cpu.idle (CPUWeight=idle) with no weight beside it.
func (sr *ServiceRecord) steadyIdle() bool {
	idle := false // the last line counts
	for _, s := range sr.cgroupSettings {
		if s.File == "cpu.idle" {
			idle = s.Value == "1"
		}
	}
	return idle && !sr.hasSteadySetting("cpu.weight")
}

// writeStartupCgroup is the write retuneStartupCgroups makes and
// readStartupCgroup the read; tests fake both, having no writable
// /sys/fs/cgroup.
var (
	writeStartupCgroup = process.WriteCgroupSetting
	readStartupCgroup  = func(cg, file string) ([]byte, error) {
		return os.ReadFile(filepath.Join(cg, file))
	}
)

// possibleCPUSet is every CPU (cpuset.cpus) or memory node
// (cpuset.mems) the kernel can have, "" if it cannot tell.
var possibleCPUSet = func(file string) string {
	path := "/sys/devices/system/cpu/possible"
	if file == "cpuset.mems" {
		path = "/sys/devices/system/node/possible"
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// holdsValue reports whether a retunable file's content holds value: a
// weight (an io.weight value may be "default N"; the file reads
// "default N" plus one line per device) or a cpuset in the kernel's
// list form, as the parser normalises both.
func holdsValue(content []byte, file, value string) bool {
	want := strings.TrimPrefix(value, "default ")
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		if file == "io.weight" {
			w, ok := strings.CutPrefix(line, "default ")
			if !ok {
				continue
			}
			line = w
		}
		return line == want
	}
	return false
}

// WriteCgroupSetting is process.WriteCgroupSetting, and lifts a cpuset
// also where the kernel refuses the empty one.
func WriteCgroupSetting(cg string, s process.CgroupSetting) error {
	err := writeStartupCgroup(cg, s)
	if errors.Is(err, syscall.ENOSPC) && s.Value == steadyDefaults[s.File] {
		// Some kernels refuse the empty cpuset under a populated cgroup
		// (measured on 6.12; systemd's write fails there too). Every
		// possible CPU lifts the restriction as well: the cgroup gets
		// what its parent has.
		if all := possibleCPUSet(s.File); all != "" {
			s.Value = all
			err = writeStartupCgroup(cg, s)
		}
	}
	return err
}

// retuneStartupCgroups changes the weights of every running service in
// svcs with startup-* values: to those values (startup, a shutdown
// begins) or back to the steady ones (the boot is over). Back to steady
// also covers a weight a start wrote and a reload has since dropped the
// startup-* line for. Best effort: a write
// that fails is logged.
//
// Back to steady writes a weight only while the cgroup still holds the
// startup value: one that differs was changed since, by slinitctl
// set-property (which writes the cgroup directly, as systemctl
// set-property --runtime), and that is the value the operator wants
// once the boot is over, as systemd's CPUWeight= from a runtime drop-in
// takes over from StartupCPUWeight=. A shutdown puts the startup weight
// back regardless, as systemd's MANAGER_STOPPING does.
func (ss *ServiceSet) retuneStartupCgroups(startup bool, svcs []Service) {
	for _, svc := range svcs {
		rec := svc.Record()
		if len(rec.startupCgroupSettings) == 0 && len(rec.startupWritten) == 0 {
			continue
		}
		if svc.State() == StateStopped {
			continue
		}
		cg := rec.OwnCgroupPath()
		if cg == "" {
			continue
		}
		var writes []process.CgroupSetting
		if startup {
			for _, s := range rec.startupCgroupSettings {
				if retunable[s.File] {
					writes = append(writes, s)
					rec.noteRetuned(s.File, s.Value)
				}
			}
		} else {
			// The startup value each weight should still hold: the
			// one a start wrote, or for a service started before the
			// startup-* line was loaded, the configured one.
			held := append([]process.CgroupSetting(nil), rec.startupWritten...)
			for _, s := range rec.startupCgroupSettings {
				if retunable[s.File] && !slices.ContainsFunc(held, func(h process.CgroupSetting) bool { return h.File == s.File }) {
					held = append(held, s)
				}
			}
			for _, h := range held {
				w := process.CgroupSetting{File: h.File, Value: rec.steadyValue(h.File)}
				if h.File == "cpu.weight" && rec.steadyIdle() {
					w = process.CgroupSetting{File: "cpu.idle", Value: "1"} // the startup weight ended it
				}
				if w.Value == "" {
					continue
				}
				rec.noteRetuned(w.File, w.Value)
				cur, err := readStartupCgroup(cg, h.File)
				if errors.Is(err, fs.ErrNotExist) {
					continue // no such controller: nothing to retune
				}
				if err == nil && !holdsValue(cur, h.File, h.Value) {
					// Changed since the start: set-property, or a
					// steady value already there. Leave it.
					continue
				}
				writes = append(writes, w)
			}
			rec.startupWritten = nil
		}
		for _, w := range writes {
			err := WriteCgroupSetting(cg, w)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				// A knob that is not there (no io controller) is
				// nothing to retune.
				phase := "after boot"
				if startup {
					phase = "shutdown"
				}
				ss.logger.Error("Service '%s': %s %s = %s: %v", rec.serviceName, phase, w.File, w.Value, err)
			}
		}
	}
}
