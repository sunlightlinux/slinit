package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// Freeze suspends the service by writing "1" to cgroup.freeze in the
// service's cgroup v2 directory. Semantically equivalent to
// `slinitctl pause` (SIGSTOP), but atomic across the whole cgroup
// tree (no race window while a fork/exec is happening) and cannot
// be bypassed by unshare(2). Returns an error if the service has
// no effective cgroup path, if cgroup v2 isn't in use, or if the
// write fails (typically because the kernel is not v2 or the path
// vanished).
//
// Idempotent: writing "1" to an already-frozen cgroup is a no-op.
//
// It takes the scheduling lock, which every start holds: a cgroup frozen
// between a start's look at it and its fork would hold PID 1. Thaw does
// not take it, nor may it ever need to.
func (sr *ServiceRecord) Freeze() error {
	sr.services.queueMu.Lock()
	defer sr.services.queueMu.Unlock()
	// As pause: the thaw came as the stop began (thawForStop), and frozen
	// now, the processes would never see its signal.
	if sr.state.Load() == StateStopping {
		return fmt.Errorf("service '%s' is stopping: not frozen", sr.serviceName)
	}
	// Frozen with the service, slinit could not thaw it.
	if own := sr.OwnCgroupPath(); own != "" && cgroupHoldsSelf(own) {
		return fmt.Errorf("service '%s': slinit itself is in its cgroup %s, or cannot tell: not frozen", sr.serviceName, own)
	}
	// The flag first: the watchdog's timeout may fall in the write.
	was := sr.frozen.Swap(true)
	if err := sr.writeFreezerState("1"); err != nil {
		sr.frozen.Store(was)
		return err
	}
	return nil
}

// Thaw resumes a frozen service by writing "0" to cgroup.freeze.
// The complement of Freeze; safe to call on a service that isn't
// currently frozen (no-op).
func (sr *ServiceRecord) Thaw() error {
	if err := sr.writeFreezerState("0"); err != nil {
		return err
	}
	// The watchdog does not count while the service is frozen, as in
	// systemd (service_freezer_action), and starts over now: before the
	// flag goes, so that the watcher never sees an old keepalive without it.
	if w, ok := sr.self.(interface{ restartWatchdog() }); ok {
		w.restartWatchdog()
	}
	sr.frozen.Store(false)
	return nil
}

// heldStill reports whether the service was frozen, or paused, by slinit:
// it then neither feeds its watchdog nor answers a health check, and is
// not to be ended for that.
func (sr *ServiceRecord) heldStill() bool {
	p, ok := sr.self.(interface{ IsPaused() bool })
	return sr.frozen.Load() || ok && p.IsPaused()
}

// thawForStop thaws a frozen service as its stop begins, whoever froze it
// (the cgroup's own file says so), as a paused one is continued
// (resumeForStop). A frozen process takes no
// signal but SIGKILL: without it the stop lasted until the stop-timeout's
// kill, with no chance to clean up, and for good with stop-timeout = 0.
func (sr *ServiceRecord) thawForStop() {
	if frozen, _ := sr.IsFrozen(); !frozen && !sr.frozen.Load() {
		return
	}
	if err := sr.Thaw(); err != nil {
		sr.services.logger.Error("Service '%s': thawing it to stop it: %v", sr.serviceName, err)
		return
	}
	sr.services.logger.Info("Service '%s': thawed to be stopped", sr.serviceName)
}

// IsFrozen reads cgroup.freeze and reports whether the service is
// currently frozen. Returns false + error if the file is unreadable
// (typically means no cgroup path, or cgroup v1 in use).
func (sr *ServiceRecord) IsFrozen() (bool, error) {
	path := sr.freezerFile()
	if path == "" {
		return false, fmt.Errorf("service '%s' has no cgroup v2 path", sr.serviceName)
	}
	return readFrozen(path)
}

func readFrozen(path string) (bool, error) {
	var data []byte
	err := process.WithDescriptorReserve(func() (err error) {
		data, err = os.ReadFile(path)
		return err
	})
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(data)) == "1", nil
}

// FreezerState is systemd's FreezerState= for the service, frozen or
// running: from the cgroup itself, so whoever froze it. The caller holds the
// scheduling lock, and calls what it returns, which reads the file, after it
// let go of it.
func (sr *ServiceRecord) FreezerState() func() string {
	path := sr.freezerFile()
	return func() string {
		if path != "" {
			if frozen, err := readFrozen(path); frozen && err == nil {
				return "frozen"
			}
		}
		return "running" // also one with no cgroup: it cannot be frozen
	}
}

func (sr *ServiceRecord) freezerFile() string {
	base := sr.OwnCgroupPath()
	if base == "" {
		return ""
	}
	return filepath.Join(base, "cgroup.freeze")
}

func (sr *ServiceRecord) writeFreezerState(v string) error {
	path := sr.freezerFile()
	if path == "" {
		return fmt.Errorf("service '%s' has no cgroup v2 path", sr.serviceName)
	}
	// With no descriptor free either: a frozen service that cannot be
	// thawed cannot even end.
	err := process.WithDescriptorReserve(func() error {
		return os.WriteFile(path, []byte(v), 0644)
	})
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
