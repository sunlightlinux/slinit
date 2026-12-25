package service

import (
	"bufio"
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// oomPollInterval is how often the watcher samples
// <cgroup>/memory.events for oom_kill / oom_group_kill counter
// increments while the kernel does not tell it of changes
// (watchCgroupFile): the file is not there, or no descriptor is free.
// Tests override via setOOMPollIntervalForTesting.
var oomPollInterval = time.Second

// oomEventGap is the least time between two looks at memory.events while it
// keeps changing. An OOM kill comes right after a change ("max"), so this is
// also how late one is acted on.
const oomEventGap = 100 * time.Millisecond

// oomWatcher follows the service's cgroup v2 memory.events file and
// applies the configured oom-policy when an OOM kill is reported.
// One per service while STARTED; cancelled in Stopped().
type oomWatcher struct {
	stop   chan struct{}
	cgPath string // the run's: a reload may set another for the next
	// launched is sent to when a process was launched in the cgroup, which
	// may have made it.
	launched chan struct{}

	// baseline is the count already dealt with; not known while the file
	// could not be read. The exit of the main process looks at it as well
	// as the poll (oomKilledMainLocked).
	mu       sync.Mutex
	baseline oomCounters
	known    bool
}

// news reports whether cur has a kill the baseline has not, and the
// baseline. The first count ever seen becomes the baseline.
func (w *oomWatcher) news(cur oomCounters) (oomCounters, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.known {
		w.baseline, w.known = cur, true
		return cur, false
	}
	return w.baseline, cur.oomKill > w.baseline.oomKill || cur.oomGroupKill > w.baseline.oomGroupKill
}

// seen makes cur the baseline: its kills have been acted on.
func (w *oomWatcher) seen(cur oomCounters) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.baseline = cur
}

// oomKilledMainLocked applies oom-policy = kill to a main process that the
// kernel's OOM killer itself has ended, before the poll came to it: the run
// ends as oom-kill, and what is left in the cgroup is killed. The poll is
// told, or it would take the kill for one of the next process, which a
// smooth recovery starts in the same state. Caller holds queueMu.
func (sr *ServiceRecord) oomKilledMainLocked(exit process.ChildExit) {
	w := sr.oomWatch
	if w == nil || sr.oomPolicy != OOMKill || sr.state.Load() != StateStarted ||
		exit.ExecErr != nil || exit.Vanished || !exit.Status.Signaled() || exit.Status.Signal() != syscall.SIGKILL {
		return
	}
	cur, err := readOOMCounters(w.cgPath + "/memory.events")
	if err != nil {
		return
	}
	if _, news := w.news(cur); !news {
		return
	}
	w.seen(cur)
	sr.services.logger.Info("Service '%s': the main process was killed by the kernel's OOM killer, applying policy=%s",
		sr.serviceName, sr.oomPolicy)
	sr.markFailedBySlinitAs("oom-kill")
	_ = process.KillCgroup(w.cgPath, syscall.SIGKILL)
}

// armOOMWatcher starts a goroutine that polls the service's cgroup
// memory.events file. No-op if the policy is OOMContinue (nothing to
// react to) or if no cgroup path is configured (no cgroup → no v2
// memory accounting → no events to read).
func (sr *ServiceRecord) armOOMWatcher() {
	sr.cancelOOMWatcher()
	if sr.oomPolicy == OOMContinue {
		return
	}
	cgPath := sr.OwnCgroupPath()
	if cgPath == "" {
		return
	}
	stop := make(chan struct{})
	watch := &oomWatcher{stop: stop, cgPath: cgPath, launched: make(chan struct{}, 1)}
	sr.oomWatch = watch

	policy := sr.oomPolicy
	svc := sr.self
	set := sr.services
	name := sr.serviceName
	eventsPath := cgPath + "/memory.events"
	interval := oomPollInterval

	// Read the baseline so we only act on increments from now on. A
	// missing file counts as zero: a cgroup not made yet has had no
	// kill. Any other failure (EMFILE) leaves the count unknown, and
	// the first read that succeeds is the baseline: taken as zero, a
	// kill the cgroup saw in an earlier run stopped the new one.
	if base, err := readOOMCounters(eventsPath); err == nil {
		watch.baseline, watch.known = base, true
	}

	sr.tellNoMemoryController(cgPath)

	crashguard.Go("service.armOOMWatcher", func() {
		w := watchCgroupFile(eventsPath, oomEventGap)
		defer func() { w.close() }()
		for {
			changed := w.changes()
			var tick <-chan time.Time
			if changed == nil {
				tick = time.After(oomPollWait(eventsPath, interval))
			}
			select {
			case <-stop:
				return
			case <-tick:
				w = watchCgroupFile(eventsPath, oomEventGap)
			case <-watch.launched:
				if w == nil {
					w = watchCgroupFile(eventsPath, oomEventGap)
				}
			case _, ok := <-changed:
				if !ok { // no longer readable: look for it again
					w.close()
					w = nil
				}
			}
			cur, err := readOOMCounters(eventsPath)
			if err != nil {
				continue
			}
			if _, news := watch.news(cur); !news {
				continue
			}
			set.queueMu.Lock()
			// Re-check under lock: the service may have stopped between
			// the event fire and us acquiring the lock, and been started
			// again with a watcher of its own.
			if sr.oomWatch != watch || svc.State() != StateStarted {
				set.queueMu.Unlock()
				return
			}
			// And the main process's own end may have dealt with it.
			baseline, news := watch.news(cur)
			if !news {
				set.queueMu.Unlock()
				continue
			}
			watch.seen(cur)
			set.logger.Info(
				"Service '%s': cgroup OOM kill observed (oom_kill=%d→%d), applying policy=%s",
				name, baseline.oomKill, cur.oomKill, policy)
			switch policy {
			case OOMStop:
				// A stop job in systemd, so its propagates-stop-to
				// reaches its targets (stopprop.go).
				svc.Record().Stop(true)
				set.propagateStop(svc)
				set.processQueuesLocked()
			case OOMKill:
				// systemd's word for this end; "signal" said only
				// that slinit's own SIGKILL had reached the process.
				sr.markFailedBySlinitAs("oom-kill")
				_ = process.KillCgroup(cgPath, syscall.SIGKILL)
				// The subsequent ChildExit (group leader killed)
				// drives the service through its normal failure path;
				// no further scheduling work is needed here. A smooth
				// recovery stays in this state: watch its process too.
				set.queueMu.Unlock()
				continue
			}
			set.queueMu.Unlock()
			return
		}
	})
}

// oomWatchLaunched is for a process launched in a service that is up: the
// first of an on-demand service makes the cgroup, which the watcher would
// look for in seconds only. Caller holds queueMu.
func (sr *ServiceRecord) oomWatchLaunched() {
	w := sr.oomWatch
	if w == nil {
		return
	}
	if w.cgPath != sr.OwnCgroupPath() { // reloaded before the launch
		sr.armOOMWatcher()
		return
	}
	sr.tellNoMemoryController(w.cgPath)
	select {
	case w.launched <- struct{}{}:
	default:
	}
}

// oomPollWait is how long to the next look at a file that is not watched. One
// that is not there has no kill to count: the cgroup is without the memory
// controller. That may change, but there is no hurry to see it.
func oomPollWait(path string, interval time.Duration) time.Duration {
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return 10 * interval
	}
	return interval
}

// tellNoMemoryController warns, once for the service, of a cgroup in which
// the policy cannot act. Caller holds queueMu.
func (sr *ServiceRecord) tellNoMemoryController(cgPath string) {
	if sr.oomNoControllerTold || hasMemoryEvents(cgPath) {
		return
	}
	sr.oomNoControllerTold = true
	logWarn(sr.services.logger, "Service '%s': oom-policy = %s cannot act: the cgroup %s has no memory controller (in a slice, a limit such as cgroup-memory-max turns it on)",
		sr.serviceName, sr.oomPolicy, cgPath)
}

// hasMemoryEvents reports false for a cgroup that is there, but not its
// memory.events. The cgroup is looked at last: it may go at any time.
func hasMemoryEvents(cgPath string) bool {
	if _, err := os.Stat(cgPath + "/memory.events"); !errors.Is(err, fs.ErrNotExist) {
		return true
	}
	_, err := os.Stat(cgPath)
	return err != nil
}

// cancelOOMWatcher stops the watcher goroutine if armed.
func (sr *ServiceRecord) cancelOOMWatcher() {
	if sr.oomWatch != nil {
		close(sr.oomWatch.stop)
		sr.oomWatch = nil
	}
}

type oomCounters struct {
	oomKill      uint64
	oomGroupKill uint64
}

// readOOMCounters parses the kernel-supplied key=value list in
// memory.events. Zeroed counters, and no error, when the file is
// missing: no event yet.
func readOOMCounters(path string) (oomCounters, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return oomCounters{}, nil
	}
	if err != nil {
		return oomCounters{}, err
	}
	defer f.Close()
	var out oomCounters
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "oom_kill":
			out.oomKill = v
		case "oom_group_kill":
			out.oomGroupKill = v
		}
	}
	return out, scanner.Err()
}

// setOOMPollIntervalForTesting overrides the watcher's poll interval.
// Restores the previous value via the returned cleanup func.
func setOOMPollIntervalForTesting(d time.Duration) func() {
	prev := oomPollInterval
	oomPollInterval = d
	return func() { oomPollInterval = prev }
}
