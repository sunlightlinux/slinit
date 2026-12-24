package service

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// cgroupLook is the wait for a cgroup that a stop could not remove to be
// empty. A service has one at most (ServiceRecord.cgroupLook), under
// queueMu; the waiting goroutine acts only while it is still its own.
type cgroupLook struct {
	path   string
	id     os.FileInfo // of the directory the run was in
	remove func(path string) error
	end    time.Time
}

const (
	cgroupLookWait = 10 * time.Second
	cgroupLookPoll = 100 * time.Millisecond // at most; the first looks are sooner
)

// lookAgainLocked has the cgroup of the run that ends removed once it is
// empty. A process the stop killed is in it until it has exited, which can be
// after the main one has, and the removal is then refused (EBUSY). Nothing
// looked again: a service with delegate did at its next start, if any, and
// another never, once a reload had given it another cgroup. The stop does not
// wait for this. Not for a service that failed before it ran in the cgroup:
// what is there is not its own. Caller holds queueMu.
func (sr *ServiceRecord) lookAgainLocked(path string, remove func(string) error, err error) {
	if !errors.Is(err, syscall.EBUSY) || sr.runCgroup.Load() == nil {
		return
	}
	fi, err := os.Stat(path)
	if err != nil {
		return
	}
	l := &cgroupLook{path: path, id: fi, remove: remove, end: time.Now().Add(cgroupLookWait)}
	sr.cgroupLook = l
	crashguard.Go("service.cgroupLook", func() {
		begun, most := time.Now(), cgroupLookPoll
		for d := 5 * time.Millisecond; !sr.lookStep(l); d = min(2*d, most) {
			time.Sleep(d)
			if time.Since(begun) > cgroupLookWait {
				most = time.Second // a start that waits for long
			}
		}
	})
}

// lookStep is one look; true ends them. Called without queueMu.
func (sr *ServiceRecord) lookStep(l *cgroupLook) bool {
	populated, _ := cgroupProcesses(l.path)

	sr.services.queueMu.Lock()
	defer sr.services.queueMu.Unlock()
	if sr.cgroupLook != l {
		return true // a later stop has its own
	}
	run := sr.runCgroup.Load()
	if run != nil && run.own == l.path {
		sr.cgroupLook = nil // a new run's, whose stop removes it
		return true
	}
	// A start on its way there may have prepared it for the run; one that is
	// given up before leaves it to this.
	starting := run == nil && sr.state.Load() != StateStopped && sr.OwnCgroupPath() == l.path
	if starting {
		// For as long as it takes, which can be a wait for a dependency.
		l.end = time.Now().Add(cgroupLookWait)
	} else if !populated {
		if fi, err := os.Stat(l.path); err != nil || !os.SameFile(fi, l.id) ||
			sr.cgroupHolders()(filepath.Clean(l.path)) != "" {
			// Gone; or made again since, perhaps by an administrator who
			// has set limits on it; or another service's now.
			sr.cgroupLook = nil
			return true
		}
		err := l.remove(l.path)
		if err == nil {
			sr.services.logger.Info("Service '%s': cgroup %s removed", sr.serviceName, l.path)
			sr.services.cgroupRemoved(l.path)
			if sr.cgroupLeft == l.path {
				sr.cgroupLeft = ""
			}
		}
		if !errors.Is(err, syscall.EBUSY) {
			sr.cgroupLook = nil
			return true
		}
	}
	if time.Now().Before(l.end) {
		return false
	}
	sr.cgroupLook = nil
	return true
}
