package service

import (
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// remain-after-exit = yes (systemd's RemainAfterExit=) keeps a process or
// bgprocess service STARTED once its process has ended without a failure:
// "active (exited)" in systemd. What the process left in the service's own
// cgroup goes on, and the stop, whenever it comes, does what the end of the
// process did not: the stop-command, the end of what is left in the cgroup,
// the finish-command. A scripted service stays started anyway.

// SetRemainAfterExit sets it.
func (sr *ServiceRecord) SetRemainAfterExit(b bool) { sr.remainAfterExit = b }

// RemainAfterExit returns it.
func (sr *ServiceRecord) RemainAfterExit() bool { return sr.remainAfterExit }

// hasExited reports whether the service is up without its process, by
// remain-after-exit, also while its stop still waits for the dependents or
// is under way. Caller holds queueMu.
func (sr *ServiceRecord) hasExited() bool {
	switch s := sr.self.(type) {
	case *ProcessService:
		return s.exited != nil
	case *BGProcessService:
		return s.exited
	}
	return false
}

// upLocked reports whether the service is up and no stop has reached it: one
// may wait for the dependents still, or a start that took one back for its
// turn. A process that ends then ends for itself: the stop has its
// stop-command to run, the start keeps the run. Caller holds queueMu.
func (sr *ServiceRecord) upLocked(stopIssued bool) bool {
	st := sr.state.Load()
	return st == StateStarted || sr.runUp && !stopIssued &&
		(st == StateStopping && sr.waitingForDeps || sr.startWaitsLocked())
}

// remainsAfterLocked reports whether the service stays started after this
// end of its main process: one that failed is acted on as ever. Caller
// holds queueMu.
func (s *ProcessService) remainsAfterLocked(exit process.ChildExit) bool {
	return s.remainAfterExit && s.upLocked(s.stopIssued) && exit.ExecErr == nil &&
		!s.demandStart && !s.recoveryUnready && !s.failedBySlinit &&
		(s.isCleanChildExit(exit) || s.failureConditions.Primary == FailNever)
}

// remainLocked notes the end of the process. Caller holds queueMu.
func (s *ProcessService) remainLocked(exit process.ChildExit) {
	s.exited = &exit
	s.cancelRuntimeMaxTimer() // systemd caps a running service alone
	s.services.logger.Info("Service '%s': process ended (%s), the service stays up (remain-after-exit)",
		s.serviceName, exitDetail(exit))
	s.endReloadExitedLocked()
}

// stopExitedLocked is the stop of a service that stayed started without its
// process. BringDown may ask again while it is under way. Caller holds
// queueMu.
func (s *ProcessService) stopExitedLocked() {
	if s.stopPID > 0 || s.stopIssued {
		return // the stop-command's end goes on with it
	}
	s.stopIssued = true
	if len(s.stopCommand) > 0 {
		s.mainGoneDuringStop = true
		if s.execStopCommand() {
			return
		}
		s.mainGoneDuringStop = false
	}
	s.endExitedLocked()
}

// endExitedLocked is the rest of that stop, once any stop-command has run:
// what is left in the cgroup is ended as for exit-type = cgroup, and then
// the exit is handled, which runs the finish-command. Caller holds queueMu.
func (s *ProcessService) endExitedLocked() {
	exit := *s.exited
	s.exited = nil
	if path := s.OwnCgroupPath(); path != "" && !s.drainSpared() {
		if populated, _ := cgroupProcesses(path); populated {
			s.stopIssued = false // nothing has been signalled yet
			s.startDrainLocked(path, exit)
			s.stopIssued = true
			s.stopDrainLocked()
			return
		}
	}
	s.finishExitLocked(exit)
}

// remainsAfterDaemonLocked is remainsAfterLocked for the end of a daemon.
// How it ended is not known to slinit, which is not its parent: where the
// service is to be restarted, that is what a failure would need, and it is
// restarted. Caller holds queueMu.
func (s *BGProcessService) remainsAfterDaemonLocked() bool {
	return s.remainAfterExit && s.upLocked(s.stopIssued) &&
		!s.failedBySlinit && !s.smoothRecovery && s.autoRestartThisRun() == RestartNever
}

// remainLocked notes the end of the daemon. Caller holds queueMu.
func (s *BGProcessService) remainLocked() {
	s.exited = true
	s.cancelRuntimeMaxTimer()
	s.endReloadExitedLocked()
}

// endReloadExitedLocked ends a reload-notify reload under way when the
// process that was to report its end has ended itself, as one may on its
// reload-signal: nobody is left to do it. The reload-post-command follows,
// but where a reload-command still runs, whose end sees to both
// (reloadSignalOne). Caller holds queueMu.
func (sr *ServiceRecord) endReloadExitedLocked() {
	sr.reloadMu.Lock()
	defer sr.reloadMu.Unlock()
	if sr.reloadCmdRunning || !sr.reloadState.CompareAndSwap(reloadSignalled, reloadDone) &&
		!sr.reloadState.CompareAndSwap(reloadReloading, reloadDone) {
		return
	}
	crashguard.Go1("service.endReloadExitedLocked/reloadNotifyDone", sr.services.reloadNotifyDone, sr.self)
}

// startedWithoutDaemonLocked ends the start of a service whose launcher has
// succeeded and left no daemon to follow. Caller holds queueMu.
func (s *BGProcessService) startedWithoutDaemonLocked() {
	s.exited = true
	s.cancelTimer()
	s.services.logger.Info("Service '%s': no daemon to follow, the service stays started (remain-after-exit)",
		s.serviceName)
	if s.state.Load() != StateStarted { // a smooth recovery's is
		s.Started()
	}
	s.cancelRuntimeMaxTimer()
	s.services.processQueuesLocked()
}

// stopExitedLocked: see ProcessService. The finish-command runs from
// Stopped. Caller holds queueMu.
func (s *BGProcessService) stopExitedLocked() {
	if s.stopPID > 0 || s.stopIssued {
		return
	}
	s.stopIssued = true
	if len(s.stopCommand) > 0 {
		s.daemonGoneDuringStop = true
		if s.execStopCommand() {
			return
		}
		s.daemonGoneDuringStop = false
	}
	s.endExitedLocked()
}

// endExitedLocked signals what is left in the service's own cgroup, as its
// kill mode has it, and stops the service once that is gone. Caller holds
// queueMu.
func (s *BGProcessService) endExitedLocked() {
	path, mode := s.OwnCgroupPath(), s.Record().KillMode()
	spared := !s.Flags.KillAllOnStop &&
		(s.Flags.SignalProcessOnly || mode == KillModeProcess || mode == KillModeNone)
	populated := false
	if path != "" && !spared {
		populated, _ = cgroupProcesses(path)
	}
	if !populated {
		s.exitedStoppedLocked()
		return
	}
	sig := s.termSignal
	if sig == 0 {
		sig = syscall.SIGTERM
	}
	s.services.logger.Info("Service '%s': sending %s to what is left in its cgroup", s.serviceName, signalName(sig))
	s.killCgroupTree(sig)
	if s.Record().sendSIGHUP && sig != syscall.SIGHUP {
		s.killCgroupTree(syscall.SIGHUP)
	}

	var killAt time.Time // zero: no final kill
	giveUp := time.Now().Add(s.stopTimeout + cgroupDrainTimeout)
	if s.stopTimeout > 0 && !s.Record().SurviveFinalKillSignal() {
		killAt = time.Now().Add(s.stopTimeout)
	}
	crashguard.Go("service.endExitedLocked", func() {
		killed := false
		for !s.exitedDrainStep(path, giveUp, &killAt, &killed) {
			time.Sleep(cgroupDrainPollInterval)
		}
	})
}

// exitedDrainStep is one look at the cgroup of endExitedLocked's stop; true
// ends the stop and the wait.
func (s *BGProcessService) exitedDrainStep(path string, giveUp time.Time, killAt *time.Time, killed *bool) bool {
	populated, _ := cgroupProcesses(path)
	s.services.queueMu.Lock()
	defer s.services.queueMu.Unlock()
	now := time.Now()
	if populated && now.Before(giveUp) {
		overdue := !killAt.IsZero() && !now.Before(*killAt)
		if !*killed && (overdue || s.services.finalKill.Load()) {
			*killed = true
			sig := s.Record().FinalKillSignal()
			if overdue {
				s.markFailedBySlinitAs("timeout")
			} else {
				sig = syscall.SIGKILL
			}
			s.services.logger.Error("Service '%s': sending %s to what is left in its cgroup",
				s.serviceName, signalName(sig))
			s.killCgroupTree(sig)
		}
		return false
	}
	if populated {
		s.services.logger.Error("Service '%s': its cgroup still has processes, proceeding with the stop", s.serviceName)
	}
	s.exitedStoppedLocked()
	return true
}

func (s *BGProcessService) exitedStoppedLocked() {
	s.exited = false
	s.stopIssued = false
	s.Stopped()
	s.services.processQueuesLocked()
}
