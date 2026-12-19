package service

import (
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// cgroupDrain is the wait of exit-type = cgroup: the main process is gone,
// its exit is not acted on until the service's cgroup is empty. There is
// one at most (ProcessService.drain), under queueMu; the waiting goroutine
// acts only while it is still its own.
type cgroupDrain struct {
	path     string
	exit     process.ChildExit
	deadline time.Time // of a stop: while the service is up, it waits for good
	stopping bool      // a stop has signalled the cgroup
	killAt   time.Time // when a stop sends the final kill; zero: never
	killed   bool      // the shutdown's last kill reached it
}

// startDrainLocked begins the wait. Caller holds queueMu.
func (s *ProcessService) startDrainLocked(path string, exit process.ChildExit) {
	d := &cgroupDrain{path: path, exit: exit, deadline: time.Now().Add(cgroupDrainTimeout)}
	s.drain = d
	if s.state.Load() == StateStopping && s.stopIssued && !s.drainSpared() {
		// The stop's timeout went with the main process: it is counted
		// here for the rest, which may not have had the signal yet. The
		// interrupt of a start went to the process group alone.
		if !s.startCut && len(s.stopCommand) == 0 && s.cgroupGetsSignal(false) {
			d.stopping = true
			s.armDrainKillLocked(d, time.Now())
		} else {
			s.stopDrainLocked()
		}
	}
	crashguard.Go1("service.startDrainLocked/waitDrain", s.waitDrain, d)
}

// waitDrain polls cgroup.events until the cgroup is empty or the time of a
// stop is up, then hands the exit to the state machine, as the service is by
// then: a stop may have begun since. A wait that goes on for long is most
// likely the service's normal life, and looks less often.
func (s *ProcessService) waitDrain(d *cgroupDrain) {
	begun := time.Now()
	for !s.drainStep(d) {
		if s.state.Load() == StateStarted && time.Since(begun) > cgroupDrainTimeout {
			time.Sleep(cgroupDrainSlowPollInterval)
			continue
		}
		time.Sleep(cgroupDrainPollInterval)
	}
}

// drainStep is one look at the cgroup; true ends the wait.
func (s *ProcessService) drainStep(d *cgroupDrain) bool {
	// A read that failed for want of a descriptor does not say the
	// cgroup is empty (cgroupProcesses): look again.
	populated, _ := cgroupProcesses(d.path)

	s.services.queueMu.Lock()
	defer s.services.queueMu.Unlock()
	if s.drain != d {
		return true
	}
	now := time.Now()
	if s.stopPID > 0 {
		// The stop-command is in the cgroup too, and has its own timeout.
		if populated {
			d.deadline = now.Add(cgroupDrainTimeout)
			return false
		}
	} else if populated && !d.stopping && s.state.Load() == StateStopping && s.stopIssued && !s.drainSpared() {
		s.stopDrainLocked() // put off until the stop-command's end
	}
	if populated && (s.state.Load() != StateStopping || s.waitingForDeps) {
		// The service goes on in these processes, for as long as they do
		// (one that is to stop waits for its dependents first). Not
		// stopIssued: a stop that found no main process has not set it.
		d.deadline = now.Add(cgroupDrainTimeout)
	}
	if populated && now.Before(d.deadline) {
		if !d.killed && s.services.finalKill.Load() && s.state.Load() == StateStopping {
			// KillActiveServices found no main process to kill.
			d.killed = true
			s.killCgroupTree(syscall.SIGKILL)
		}
		if !d.killAt.IsZero() && !now.Before(d.killAt) {
			d.killAt = time.Time{}
			s.markFailedBySlinitAs("timeout")
			s.drainFinalKillLocked()
		}
		return false
	}
	if populated {
		s.services.logger.Error(
			"Service '%s': cgroup drain timed out, proceeding with stop-transition", s.serviceName)
	}
	s.drain = nil
	s.finishExitLocked(d.exit)
	return true
}

// stopDrainLocked is the stop of a service whose main process has exited
// while others still run in its cgroup (exit-type = cgroup). They are what
// the service is now, so the stop signal goes to the cgroup, and the final
// kill after the stop-timeout; kill-mode = mixed, which has nothing left to
// signal alone, goes straight to the final kill, as systemd does. The drain
// wait, still running, ends the stop. It reports whether there is one to
// wait for: not when the kill mode spares them. Caller holds queueMu.
func (s *ProcessService) stopDrainLocked() bool {
	d := s.drain
	if d == nil {
		return false
	}
	if d.stopping || s.stopPID > 0 {
		// Signalled, or to be once the stop-command, which commonly ends
		// the main process and then cleans up, is done (drainStep).
		return true
	}
	if s.drainSpared() {
		s.drain = nil
		if len(s.finishCommand) == 0 {
			return false
		}
		s.finishExitLocked(d.exit) // still owed; it ends the stop
		return true
	}
	d.stopping = true
	now := time.Now()
	d.deadline = now.Add(cgroupDrainTimeout)
	if s.Record().KillMode() == KillModeMixed && !s.Flags.KillAllOnStop && !s.Record().SurviveFinalKillSignal() {
		s.drainFinalKillLocked()
		return true
	}
	sig := s.pickStopSignal()
	s.services.logger.Info("Service '%s': main process gone, sending %s to its cgroup",
		s.serviceName, signalName(sig))
	s.killCgroupTree(sig)
	if s.Record().sendSIGHUP && sig != syscall.SIGHUP {
		s.killCgroupTree(syscall.SIGHUP)
	}
	s.armDrainKillLocked(d, now)
	return true
}

// drainSpared reports whether the kill mode leaves the cgroup's processes
// alone.
func (s *ProcessService) drainSpared() bool {
	mode := s.Record().KillMode()
	return !s.Flags.KillAllOnStop &&
		(s.Flags.SignalProcessOnly || mode == KillModeProcess || mode == KillModeNone)
}

// armDrainKillLocked has the final kill follow the stop signal, sent now,
// after the stop-timeout. Caller holds queueMu.
func (s *ProcessService) armDrainKillLocked(d *cgroupDrain, now time.Time) {
	if s.stopTimeout <= 0 {
		return
	}
	d.deadline = d.deadline.Add(s.stopTimeout)
	if !s.Record().SurviveFinalKillSignal() {
		d.killAt = now.Add(s.stopTimeout)
	}
}

func (s *ProcessService) drainFinalKillLocked() {
	sig := s.Record().FinalKillSignal()
	s.services.logger.Error("Service '%s': sending %s to what is left in its cgroup",
		s.serviceName, signalName(sig))
	s.killCgroupTree(sig)
}
