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
	if err := sr.writeFreezerState("1"); err != nil {
		return err
	}
	sr.frozen.Store(true)
	return nil
}

// Thaw resumes a frozen service by writing "0" to cgroup.freeze.
// The complement of Freeze; safe to call on a service that isn't
// currently frozen (no-op).
func (sr *ServiceRecord) Thaw() error {
	if err := sr.writeFreezerState("0"); err != nil {
		return err
	}
	sr.frozen.Store(false)
	return nil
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
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(string(data)) == "1", nil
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
