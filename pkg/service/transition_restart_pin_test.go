package service

import "testing"

// Scenarios for the restart and pin paths on the transition harness
// (testsvc_test.go), each with a request arriving while a service is
// observably STARTING or STOPPING. Expected behaviour is dinit 0.23.0's
// (service.cc: restart, do_start, do_stop, stopped, pin_start, pin_stop,
// unpin; tests.cc: test_pin1..10, test_other3..5, test_restart_stop1..4)
// unless slinit's own documentation says otherwise, which each case
// notes where it does.
//
// Restart comes in two forms. ServiceRecord.Restart is dinit's
// restart(): only a STARTED service, stopped with its hard dependents
// and started again (PREPARED_BY and the calendar use it). `slinitctl
// restart` is instead a stop and a start, either in one request (the
// restart flag: StopService then StartService under the daemon) or as
// two (StopFlagRestarting, MarkRestarting first); restartReq plays the
// daemon's half of both. The two differ for a hard dependent: restart()
// brings it back, the stop half of `slinitctl restart` stops it for good,
// as slinitctl(8) documents for stop.

// restartReq is what the daemon does for `slinitctl restart`:
// MarkRestarting, the stop, then the start (connection.go
// handleStopService with the restart flag).
func restartReq(set *ServiceSet, s Service) {
	set.MarkRestartingService(s)
	set.StopService(s)
	set.StartServiceUnlessShuttingDown(s, false)
}

// crash plays a started service's process dying: dinit's
// test_service::failed() (a forced stop with a failure reason), which is
// also what ProcessService's handleTerminationLocked does with the
// record. Auto-restart, if set, then decides in doStop.
func crash(set *ServiceSet, s *testSvc) {
	set.WithGraphLock(func() {
		s.Record().stopReason = ReasonTerminated
		s.ForcedStop()
		set.processQueuesLocked()
	})
}

// stoppedNow and startedNow complete a held transition the way a
// process monitor does: under queueMu, then the queues drained.
func stoppedNow(set *ServiceSet, s *testSvc) {
	set.WithGraphLock(func() {
		s.Stopped()
		set.processQueuesLocked()
	})
}

func startedNow(set *ServiceSet, s *testSvc) {
	set.WithGraphLock(func() {
		s.Started()
		set.processQueuesLocked()
	})
}

func listen(s Service) *eventRecorder {
	r := &eventRecorder{}
	s.Record().AddListener(r)
	return r
}

func wantCounts(t *testing.T, s *testSvc, up, down int) {
	t.Helper()
	if s.upCount != up || s.downCount != down {
		t.Errorf("%s: BringUp %d / BringDown %d, want %d / %d", s.Name(), s.upCount, s.downCount, up, down)
	}
}

func wantState(t *testing.T, s Service, st ServiceState) {
	t.Helper()
	if s.State() != st {
		t.Errorf("%s: state %v, want %v", s.Name(), s.State(), st)
	}
}

func wantActive(t *testing.T, set *ServiceSet, n int) {
	t.Helper()
	if got := set.CountActiveServices(); got != n {
		t.Errorf("active services = %d, want %d", got, n)
	}
}

// --- restart ---

// Restart of a service still STARTING. dinit's restart() refuses
// anything not STARTED; `slinitctl restart` (stop + start) of an
// uninterruptible start becomes a start: the stop is put off and the
// start takes it back, so the run that is coming up is the fresh run.
// Nothing is brought down, nothing brought up twice, one Started event,
// no cancellation reported.
func TestScenarioRestartWhileStartingIsOneStart(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "svc")[0]
	s.autoStart = false
	ev := listen(s)

	set.StartService(s)
	if s.State() != StateStarting {
		t.Fatalf("want STARTING, got %v", s.State())
	}
	var issued bool
	set.WithGraphLock(func() { issued = s.Restart() })
	if issued {
		t.Errorf("Restart() of a STARTING service was issued; dinit restarts only a STARTED one")
	}
	restartReq(set, s)
	wantState(t, s, StateStarting)
	wantCounts(t, s, 1, 0)

	startedNow(set, s)
	wantState(t, s, StateStarted)
	wantCounts(t, s, 1, 0)
	if n := ev.count(EventStarted); n != 1 {
		t.Errorf("Started events = %d, want 1", n)
	}
	if n := ev.count(EventStopped) + ev.count(EventStartCancelled); n != 0 {
		t.Errorf("a restart folded into a start reported %d stop/cancel events", n)
	}
	if s.IsRestarting() {
		t.Errorf("restarting flag outlived the restart")
	}
	wantActive(t, set, 1)
}

// `slinitctl restart` of a service already STOPPING (another stop under
// way): the stop is not issued twice, and the start comes once the stop
// is over — exactly one more BringUp.
func TestScenarioRestartWhileStoppingStartsOnceAfterStop(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "svc")[0]
	s.autoStop = false
	set.StartService(s)
	set.StopService(s)
	if s.State() != StateStopping {
		t.Fatalf("want STOPPING, got %v", s.State())
	}

	restartReq(set, s)
	wantState(t, s, StateStopping)
	wantCounts(t, s, 1, 1)

	stoppedNow(set, s)
	wantState(t, s, StateStarted)
	wantCounts(t, s, 2, 1)
	wantActive(t, set, 1)
	if s.IsRestarting() {
		t.Errorf("restarting flag outlived the restart")
	}
}

// dinit test_restart_stop1: a stop that arrives in the stop phase of a
// restart calls the restart off.
func TestScenarioStopDuringRestartStopPhaseCancelsRestart(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "svc")[0]
	s.autoStop = false
	ev := listen(s)
	set.StartService(s)

	set.WithGraphLock(func() {
		if !s.Restart() {
			t.Fatalf("Restart() of a STARTED service refused")
		}
		set.processQueuesLocked()
	})
	if s.State() != StateStopping || s.TargetState() != StateStarted {
		t.Fatalf("want STOPPING toward STARTED, got %v toward %v", s.State(), s.TargetState())
	}

	set.StopService(s)
	wantState(t, s, StateStopping)
	if s.TargetState() != StateStopped {
		t.Errorf("target %v after the stop, want STOPPED", s.TargetState())
	}

	stoppedNow(set, s)
	wantState(t, s, StateStopped)
	wantCounts(t, s, 1, 1)
	wantActive(t, set, 0)
	if n := ev.count(EventStarted); n != 1 {
		t.Errorf("Started events = %d, want only the first start", n)
	}
}

// A start of a service in the stop phase of its restart, still waiting
// for its hard dependent to stop, does not take the restart back: a
// restart forces the stop (dinit's restart() sets force_stop, and
// can_interrupt_stop refuses a forced stop), so the service is brought
// down and up exactly once, and its dependent comes back after it.
func TestScenarioStartDuringRestartStopPhaseDoesNotCancelIt(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "s1", "s2")
	s1, s2 := sv[0], sv[1]
	s2.Record().AddDep(s1, DepRegular)
	set.StartService(s2)
	set.StartService(s1)
	s1.autoStop, s2.autoStop = false, false
	ev := listen(s1)

	set.WithGraphLock(func() {
		s1.Restart()
		set.processQueuesLocked()
	})
	wantState(t, s1, StateStopping)
	wantCounts(t, s1, 1, 0)

	set.StartService(s1)
	if n := ev.count(EventStopCancelled); n != 0 {
		t.Errorf("a start cancelled the stop phase of a restart")
	}
	wantState(t, s1, StateStopping)

	stoppedNow(set, s2)
	wantCounts(t, s1, 1, 1)
	stoppedNow(set, s1)
	wantState(t, s1, StateStarted)
	wantState(t, s2, StateStarted)
	wantCounts(t, s1, 2, 1)
	wantCounts(t, s2, 2, 1)
	wantActive(t, set, 2)
}

// dinit test_restart_stop3: a restart stops the hard dependent with the
// service; a stop of the dependent during that phase calls off both
// restarts, since nothing else wants the service. The service is not
// brought down while its dependent is still STOPPING.
func TestScenarioDependentStopDuringRestartCancelsBoth(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "s1", "s2")
	s1, s2 := sv[0], sv[1]
	s1.autoStop, s2.autoStop = false, false
	s2.Record().AddDep(s1, DepRegular)
	set.StartService(s2)

	set.WithGraphLock(func() {
		s1.Restart()
		set.processQueuesLocked()
	})
	wantState(t, s1, StateStopping)
	wantState(t, s2, StateStopping)
	wantCounts(t, s1, 1, 0) // waits for s2

	set.StopService(s2)
	wantState(t, s1, StateStopping)
	wantState(t, s2, StateStopping)

	stoppedNow(set, s2)
	wantState(t, s2, StateStopped)
	wantCounts(t, s1, 1, 1)
	stoppedNow(set, s1)
	wantState(t, s1, StateStopped)
	wantCounts(t, s1, 1, 1)
	wantCounts(t, s2, 1, 1)
	wantActive(t, set, 0)
}

// dinit test_restart_stop4: as above with the service also explicitly
// started; its own restart stands, the dependent's does not.
func TestScenarioDependentStopDuringRestartKeepsActiveDependencyRestart(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "s1", "s2")
	s1, s2 := sv[0], sv[1]
	s1.autoStop, s2.autoStop = false, false
	s2.Record().AddDep(s1, DepRegular)
	set.StartService(s2)
	set.StartService(s1)

	set.WithGraphLock(func() {
		s1.Restart()
		set.processQueuesLocked()
	})
	set.StopService(s2)
	stoppedNow(set, s2)
	stoppedNow(set, s1)

	wantState(t, s2, StateStopped)
	wantState(t, s1, StateStarted)
	wantCounts(t, s1, 2, 1)
	wantCounts(t, s2, 1, 1)
	wantActive(t, set, 1)
}

// A restart of a dependency brings its hard dependent down first and
// back up last: the dependency is not brought down under the running
// dependent, and the dependent not brought up before the dependency is
// STARTED again. Each is brought down and up exactly once.
func TestScenarioRestartOrdersHardDependentAroundDependency(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "dep", "app")
	dep, app := sv[0], sv[1]
	app.Record().AddDep(dep, DepRegular)
	set.StartService(app)
	dep.autoStop, app.autoStop, dep.autoStart = false, false, false

	set.WithGraphLock(func() {
		dep.Restart()
		set.processQueuesLocked()
	})
	wantCounts(t, dep, 1, 0)
	wantCounts(t, app, 1, 1)

	stoppedNow(set, app)
	wantCounts(t, dep, 1, 1)
	if app.upCount != 1 {
		t.Errorf("dependent brought up before its dependency stopped (upCount %d)", app.upCount)
	}
	stoppedNow(set, dep)
	wantState(t, dep, StateStarting)
	if app.upCount != 1 {
		t.Errorf("dependent brought up before its dependency restarted (upCount %d)", app.upCount)
	}
	startedNow(set, dep)
	wantState(t, dep, StateStarted)
	wantState(t, app, StateStarted)
	wantCounts(t, dep, 2, 1)
	wantCounts(t, app, 2, 1)
	wantActive(t, set, 2)
}

// `slinitctl restart dep` with a hard dependent, its stop held: the
// dependent is stopped and stays stopped (slinitctl(8): restart is a
// stop then a start, and a stop takes the hard dependents down; dinit's
// restart() would bring it back). dep is brought down only once the
// dependent has stopped, and up once after.
func TestScenarioClientRestartStopsHardDependentForGood(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "dep", "app")
	dep, app := sv[0], sv[1]
	app.Record().AddDep(dep, DepRegular)
	set.StartService(app)
	set.StartService(dep)
	app.autoStop = false

	restartReq(set, dep)
	wantState(t, app, StateStopping)
	wantCounts(t, dep, 1, 0)

	stoppedNow(set, app)
	wantState(t, app, StateStopped)
	wantState(t, dep, StateStarted)
	wantCounts(t, dep, 2, 1)
	wantCounts(t, app, 1, 1)
	wantActive(t, set, 1)
}

// `slinitctl restart app` while app is STOPPING because its hard
// dependency is being stopped under it, the dependency still waiting
// for app to go. dinit's do_start: the dependency's stop, not yet past
// its dependents, can be interrupted, so app's start takes it back
// (StopCancelled) instead of waiting it out — the dependency is never
// brought down. app finishes its own stop, then comes back once, after
// the dependency is STARTED again.
func TestScenarioRestartWhileHardDependencyStopping(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "dep", "app")
	dep, app := sv[0], sv[1]
	app.Record().AddDep(dep, DepRegular)
	set.StartService(app)
	dep.autoStop, app.autoStop = false, false
	ev := listen(dep)

	set.StopService(dep)
	wantState(t, dep, StateStopping)
	wantState(t, app, StateStopping)

	restartReq(set, app)
	wantState(t, dep, StateStopping)
	wantCounts(t, app, 1, 1)
	stoppedNow(set, app)

	wantState(t, dep, StateStarted)
	wantState(t, app, StateStarted)
	if dep.downCount != 0 {
		t.Errorf("dependency brought down although a dependent wanted it back (downCount %d)", dep.downCount)
	}
	if n := ev.count(EventStopCancelled); n != 1 {
		t.Errorf("dependency StopCancelled events = %d, want 1", n)
	}
	wantCounts(t, app, 2, 1)
	wantActive(t, set, 2)

	// And the restart leaves nothing behind: a stop takes both down.
	dep.autoStop, app.autoStop = true, true
	set.StopService(dep)
	wantState(t, dep, StateStopped)
	wantState(t, app, StateStopped)
	wantActive(t, set, 0)
}

// --- auto-restart ---

// An explicit stop that arrives while an auto-restart is in its stop
// phase calls the restart off (dinit: stop() sets desired STOPPED, and
// stopped() restarts only toward STARTED).
func TestScenarioStopDuringAutoRestartStopPhaseWins(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "svc")[0]
	s.SetAutoRestart(RestartAlways)
	ev := listen(s)
	set.StartService(s)
	s.autoStop = false

	crash(set, s)
	if s.State() != StateStopping || s.TargetState() != StateStarted {
		t.Fatalf("crash: want STOPPING toward STARTED, got %v toward %v", s.State(), s.TargetState())
	}
	set.StopService(s)
	stoppedNow(set, s)

	wantState(t, s, StateStopped)
	wantCounts(t, s, 1, 1)
	wantActive(t, set, 0)
	if n := ev.count(EventStarted); n != 1 {
		t.Errorf("Started events = %d, want 1 (no restart)", n)
	}
}

// `stop --pin` in the stop phase of an auto-restart, then a dependent's
// start that asks for the service again: the stop pin wins, the service
// does not restart when its stop completes, and the dependent's start
// fails rather than waiting for good.
func TestScenarioPinStopDuringAutoRestartRefusesRestart(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "svc", "dept")
	s, dept := sv[0], sv[1]
	dept.Record().AddDep(s, DepRegular)
	s.SetAutoRestart(RestartAlways)
	set.StartService(s)
	s.autoStop = false

	crash(set, s)
	wantState(t, s, StateStopping)
	set.StopService(s)
	set.PinStopService(s)
	set.StartService(dept)
	wantState(t, dept, StateStarting)

	stoppedNow(set, s)
	wantState(t, s, StateStopped)
	wantCounts(t, s, 1, 1)
	wantState(t, dept, StateStopped)
	wantCounts(t, dept, 0, 0)
	if r := dept.StopReason(); r != ReasonDepFailed {
		t.Errorf("dependent stop reason %v, want DepFailed", r)
	}
	wantActive(t, set, 0)
}

// A start that arrives while an auto-restart is in its stop phase joins
// it: one restart, not two, and the service counted active once.
func TestScenarioStartDuringAutoRestartStopPhaseRestartsOnce(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "svc")[0]
	s.SetAutoRestart(RestartAlways)
	set.StartService(s)
	s.autoStop = false

	crash(set, s)
	set.StartService(s)
	wantCounts(t, s, 1, 1)
	stoppedNow(set, s)

	wantState(t, s, StateStarted)
	wantCounts(t, s, 2, 1)
	wantActive(t, set, 1)
	if s.RestartCount() != 1 {
		t.Errorf("restart count %d, want 1", s.RestartCount())
	}
	// And it still stops for good when asked.
	s.autoStop = true
	set.StopService(s)
	wantState(t, s, StateStopped)
	wantActive(t, set, 0)
}

// An auto-restart of a service whose hard dependent is pinned started
// (dinit test_pin1 with the crash held): the pin keeps the dependent up,
// so the crashed service is held too; unpinning lets the deferred stop
// go through, and with nothing to start it again the whole chain stops.
func TestScenarioCrashUnderPinnedDependentDeferredUntilUnpin(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "s1", "s2", "s3")
	s1, s2, s3 := sv[0], sv[1], sv[2]
	s2.Record().AddDep(s1, DepRegular)
	s3.Record().AddDep(s2, DepRegular)
	s2.SetAutoRestart(RestartAlways)
	set.PinStartService(s3)
	set.StartService(s3)

	set.WithGraphLock(func() {
		s2.Record().stopReason = ReasonTerminated
		s2.ForcedStop()
		s2.Stop(true)
		set.processQueuesLocked()
	})
	for _, s := range sv {
		wantState(t, s, StateStarted)
		wantCounts(t, s, 1, 0)
	}

	set.UnpinService(s3)
	for _, s := range sv {
		wantState(t, s, StateStopped)
		wantCounts(t, s, 1, 1)
	}
	wantActive(t, set, 0)
}

// --- restart-delay ---

// A start that arrives while a restart waits out its restart-delay takes
// the restart over: the service starts at once, is counted active once,
// and the timer, firing late, changes nothing.
func TestScenarioStartDuringRestartDelayTakesOverRestart(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "svc")[0]
	s.SetAutoRestart(RestartAlways)
	s.delayRestart = true
	set.StartService(s)

	crash(set, s)
	if s.State() != StateStopped || !s.restartArmed {
		t.Fatalf("want STOPPED with the restart-delay armed, got %v armed=%v", s.State(), s.restartArmed)
	}
	wantActive(t, set, 1)

	set.StartService(s)
	wantState(t, s, StateStarted)
	wantCounts(t, s, 2, 1)
	if s.restartArmed {
		t.Errorf("restart-delay still armed after the start took the restart over")
	}
	s.restartArmed = true // a timer that fires anyway, past its Stop
	s.fireRestartDelay()
	wantCounts(t, s, 2, 1)
	wantActive(t, set, 1)

	set.StopService(s)
	wantActive(t, set, 0)
}

// A stop that arrives while a restart waits out its restart-delay calls
// the restart off and drops the active count; the timer then does
// nothing.
func TestScenarioStopDuringRestartDelayAbandonsRestart(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "svc")[0]
	s.SetAutoRestart(RestartAlways)
	s.delayRestart = true
	set.StartService(s)
	crash(set, s)

	set.StopService(s)
	wantState(t, s, StateStopped)
	wantActive(t, set, 0)
	if s.restartArmed {
		t.Errorf("restart-delay still armed after the stop")
	}
	s.fireRestartDelay()
	wantCounts(t, s, 1, 1)
	wantActive(t, set, 0)
}

// A crash of a dependency with restart-delay under a hard dependent
// that restarts too (dinit tests.cc:214: the dependent restarts and
// takes the dependency with it). The dependent comes back at once and
// waits, STARTING, for the dependency's delay. Expiry: both come up,
// once each. A stop of the waiting dependent instead: the dependency's
// restart is called off with it, and nothing stays counted active.
func TestScenarioRestartDelayWithWaitingHardDependent(t *testing.T) {
	setup := func(t *testing.T) (*ServiceSet, *testSvc, *testSvc) {
		set, _ := newTestSet()
		sv := addTestSvcs(t, set, "dep", "app")
		dep, app := sv[0], sv[1]
		app.Record().AddDep(dep, DepRegular)
		dep.SetAutoRestart(RestartAlways)
		app.SetAutoRestart(RestartAlways)
		dep.delayRestart = true
		set.StartService(app)

		crash(set, dep)
		if dep.State() != StateStopped || !dep.restartArmed {
			t.Fatalf("want dep STOPPED with its restart-delay armed, got %v armed=%v", dep.State(), dep.restartArmed)
		}
		if app.State() != StateStarting || app.upCount != 1 {
			t.Fatalf("want app STARTING and waiting, got %v upCount=%d", app.State(), app.upCount)
		}
		return set, dep, app
	}

	t.Run("expiry", func(t *testing.T) {
		set, dep, app := setup(t)
		dep.fireRestartDelay()
		wantState(t, dep, StateStarted)
		wantState(t, app, StateStarted)
		wantCounts(t, dep, 2, 1)
		wantCounts(t, app, 2, 1)
		wantActive(t, set, 2)
	})

	t.Run("dependent stopped first", func(t *testing.T) {
		set, dep, app := setup(t)
		set.StopService(app)
		wantState(t, app, StateStopped)
		wantState(t, dep, StateStopped)
		if dep.restartArmed {
			t.Errorf("dependency's restart-delay still armed with nothing wanting it")
		}
		dep.fireRestartDelay()
		wantCounts(t, dep, 1, 1)
		// app's second BringDown ends the start that was waiting:
		// dinit's do_stop brings a STARTING service down too, once
		// its dependents are, whether or not it got as far as
		// bring_up.
		wantCounts(t, app, 1, 2)
		wantActive(t, set, 0)
	})
}

// --- pins ---

// A stop of a dependency of a service pinned while it was STARTING is
// put off by the pin (it reaches the dependency as a dependent pin),
// and carried out when the pin goes: dinit test_pin3 and test_pin8 with
// the pinned service mid-start.
func TestScenarioPinWhileStartingDefersDependencyStopUntilUnpin(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "s1", "s2")
	s1, s2 := sv[0], sv[1]
	s2.Record().AddDep(s1, DepRegular)
	s2.autoStart = false
	set.StartService(s2)
	wantState(t, s2, StateStarting)
	set.PinStartService(s2)

	set.StopService(s1)
	wantState(t, s1, StateStarted)
	wantState(t, s2, StateStarting)
	wantCounts(t, s1, 1, 0)

	startedNow(set, s2)
	wantState(t, s2, StateStarted)
	wantState(t, s1, StateStarted)

	set.UnpinService(s2)
	wantState(t, s1, StateStopped)
	wantState(t, s2, StateStopped)
	wantCounts(t, s1, 1, 1)
	wantCounts(t, s2, 1, 1)
	wantActive(t, set, 0)
}

// `stop --pin` while an uninterruptible start is under way: the stop is
// put off until the start completes, then made, and the pin then
// refuses a start (dinit test_pin7), including the one a dependent's
// start asks for (test_pin10: the dependent fails). Unpinning starts
// nothing.
func TestScenarioPinStopWhileStartingStopsThenRefusesStarts(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "svc", "dept")
	s, dept := sv[0], sv[1]
	dept.Record().AddDep(s, DepRegular)
	s.autoStart = false

	set.StartService(s)
	set.StopService(s)
	set.PinStopService(s)
	wantState(t, s, StateStarting)
	wantCounts(t, s, 1, 0)

	startedNow(set, s)
	wantState(t, s, StateStopped)
	wantCounts(t, s, 1, 1)

	set.StartService(s)
	wantState(t, s, StateStopped)
	wantCounts(t, s, 1, 1)

	set.StartService(dept)
	wantState(t, dept, StateStopped)
	wantCounts(t, dept, 0, 0)
	if r := dept.StopReason(); r != ReasonDepFailed {
		t.Errorf("dependent stop reason %v, want DepFailed", r)
	}
	wantActive(t, set, 0)

	set.UnpinService(s)
	wantState(t, s, StateStopped)
	wantCounts(t, s, 1, 1)
	wantActive(t, set, 0)
}

// A waits-for dependent of a stop-pinned service starts without it
// (dinit test_pin9), and the pinned service does not start when the pin
// goes.
func TestScenarioStopPinnedSoftDependencyIsSkipped(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "s1", "s2")
	s1, s2 := sv[0], sv[1]
	s2.Record().AddDep(s1, DepWaitsFor)
	set.PinStopService(s1)

	set.StartService(s2)
	wantState(t, s2, StateStarted)
	wantState(t, s1, StateStopped)
	set.UnpinService(s1)
	wantState(t, s1, StateStopped)
	wantCounts(t, s1, 0, 0)
	wantActive(t, set, 1)
}

// `start --pin` that arrives while the service is STOPPING, then unpin
// before the stop is over: the unpin drops only the pin, the start
// stands, and the service comes back once.
func TestScenarioUnpinWhileStoppingKeepsPendingStart(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "svc")[0]
	s.autoStop = false
	set.StartService(s)
	set.StopService(s)
	set.StartServiceUnlessShuttingDown(s, true)
	wantState(t, s, StateStopping)
	if !s.IsStartPinned() {
		t.Fatalf("not pinned")
	}

	set.UnpinService(s)
	wantState(t, s, StateStopping)
	stoppedNow(set, s)
	wantState(t, s, StateStarted)
	wantCounts(t, s, 2, 1)
	wantActive(t, set, 1)

	s.autoStop = true
	set.StopService(s)
	wantState(t, s, StateStopped)
	wantActive(t, set, 0)
}

// Release of a pinned service while it is STARTING, then unpin while it
// is still STARTING: the release is owed and is carried out by the
// unpin itself, not left for Started — the start, interruptible here,
// is cut short, and the service never reports STARTED. (dinit's unpin
// acts on a STARTED service only; slinit's Unpin documents the STARTING
// case, for a service that may never start on its own.) Uninterruptible,
// the start completes and the service then stops.
func TestScenarioUnpinWhileStartingCarriesOutRelease(t *testing.T) {
	for _, interruptible := range []bool{true, false} {
		name := "uninterruptible"
		if interruptible {
			name = "interruptible"
		}
		t.Run(name, func(t *testing.T) {
			set, _ := newTestSet()
			s := addTestSvcs(t, set, "svc")[0]
			s.autoStart = false
			s.interruptible = interruptible
			ev := listen(s)
			set.StartServiceUnlessShuttingDown(s, true)
			set.ReleaseService(s)
			wantState(t, s, StateStarting)
			wantCounts(t, s, 1, 0)

			set.UnpinService(s)
			if interruptible {
				wantState(t, s, StateStopped)
				wantCounts(t, s, 1, 1)
				if n := ev.count(EventStartCancelled); n != 1 {
					t.Errorf("StartCancelled events = %d, want 1", n)
				}
			} else {
				wantState(t, s, StateStarting)
				wantCounts(t, s, 1, 0)
				startedNow(set, s)
				wantState(t, s, StateStopped)
				wantCounts(t, s, 1, 1)
			}
			if interruptible && ev.count(EventStarted) != 0 {
				t.Errorf("an interrupted start reported STARTED")
			}
			wantActive(t, set, 0)
		})
	}
}

// A stop of a pinned service that is STARTING is put off; a start that
// follows takes it back, so when the pin goes the service stays up with
// its dependency (dinit test_pin2 and test_pin3 without the forced
// stop). The put-off stop must not have released the dependency.
func TestScenarioStartAfterDeferredStopOfPinnedServiceWins(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "dep", "svc")
	dep, s := sv[0], sv[1]
	s.Record().AddDep(dep, DepRegular)
	s.autoStart = false
	set.StartServiceUnlessShuttingDown(s, true)
	wantState(t, s, StateStarting)

	set.StopService(s)
	wantState(t, s, StateStarting)
	wantState(t, dep, StateStarted)
	set.StartService(s)
	startedNow(set, s)
	wantState(t, s, StateStarted)

	set.UnpinService(s)
	wantState(t, s, StateStarted)
	wantState(t, dep, StateStarted)
	wantCounts(t, s, 1, 0)
	wantCounts(t, dep, 1, 0)
	wantActive(t, set, 2)

	set.StopService(s)
	wantState(t, s, StateStopped)
	wantState(t, dep, StateStopped)
	wantActive(t, set, 0)
}

// A pinned service released while STARTING comes up wanting to stop, and
// the pin puts the stop off: it is STARTED until the unpin. A dependent
// that started meanwhile and waits for it must be told it has started —
// Started returned after the refused stop without telling it, so the
// dependent stayed STARTING for good, with no timer to end it (a
// start-timeout is armed only once the dependent's own process runs),
// and its client waited with it. dinit's started() has the same early
// return. The unpin then does the stop it put off.
//
//	slinitctl start --pin db    db slow to start
//	slinitctl release db        db still STARTING, to stop once up
//	slinitctl start app         app -> db, app waits for db
//	db comes up                 db STARTED (pinned): app must start
func TestScenarioPinnedReleasedDependencyStartTellsWaitingDependent(t *testing.T) {
	for _, dt := range []DependencyType{DepRegular, DepWaitsFor, DepMilestone, DepAfter} {
		t.Run(dt.String(), func(t *testing.T) {
			set, _ := newTestSet()
			sv := addTestSvcs(t, set, "db", "app")
			db, app := sv[0], sv[1]
			app.Record().AddDep(db, dt)
			db.autoStart = false
			set.StartServiceUnlessShuttingDown(db, true)
			set.ReleaseService(db)
			set.StartService(app)
			wantState(t, db, StateStarting)
			wantState(t, app, StateStarting)

			startedNow(set, db)
			wantState(t, db, StateStarted)
			wantState(t, app, StateStarted)

			set.UnpinService(db)
			for _, s := range sv {
				if st := s.State(); st == StateStarting || st == StateStopping {
					t.Errorf("%s %v after the unpin", s.Name(), st)
				}
			}
		})
	}
}

// A restart of a dependency while its dependent's start cannot be
// interrupted, then `start --pin` of the dependent: the dependency waits
// in STOPPING for the dependent, which comes up pinned. Started would
// restart it with the dependency, but the pin puts that off — and the
// unpin forgot it: the dependent stayed up without its dependency, and
// the dependency stayed STOPPING for good (and the restart client with
// it) until the shutdown. Once the pin is gone, the dependent restarts
// with the dependency, as it would have unpinned.
//
//	slinitctl start app          app -> db, app slow to start
//	slinitctl restart db         db waits in STOPPING for app
//	slinitctl start --pin app    app comes up pinned; db still waits
//	slinitctl unpin app          app restarts with db
func TestScenarioUnpinRestartsWithStoppingDependency(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	app.Record().AddDep(db, DepRegular)
	app.autoStart = false
	set.StartService(app)
	wantState(t, app, StateStarting)

	restartReq(set, db)
	wantState(t, db, StateStopping)
	set.StartServiceUnlessShuttingDown(app, true)
	startedNow(set, app)
	wantState(t, app, StateStarted)
	wantState(t, db, StateStopping)

	app.autoStart = true
	set.UnpinService(app)
	wantState(t, db, StateStarted)
	wantState(t, app, StateStarted)
	wantCounts(t, db, 2, 1)
	wantCounts(t, app, 2, 1)
	wantActive(t, set, 2)
}

// The same through the other door that drops a start pin: the pin on a
// dependent reaches app as a dependent pin, and its removal (the
// dept-pin recompute in DoPropagation) must restart app with db too.
//
//	top -> app -> db, app slow to start
//	slinitctl restart db; start --pin top; start app
//	app comes up; slinitctl unpin top    all three STARTED
func TestScenarioDeptUnpinRestartsWithStoppingDependency(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app", "top")
	db, app, top := sv[0], sv[1], sv[2]
	app.Record().AddDep(db, DepRegular)
	top.Record().AddDep(app, DepRegular)
	app.autoStart = false
	set.StartService(app)
	restartReq(set, db)
	wantState(t, db, StateStopping)
	set.StartServiceUnlessShuttingDown(top, true)
	set.StartService(app)
	startedNow(set, app)
	wantState(t, db, StateStopping)

	app.autoStart = true
	set.UnpinService(top)
	for _, s := range sv {
		wantState(t, s, StateStarted)
	}
	wantCounts(t, db, 2, 1)
	wantCounts(t, app, 2, 1)
}

// A stops-last service is unpinned and pinned again by the shutdown
// (StopAllServices): that unpin must not restart it with a dependency
// stopping for it, which stopped it there and then, before the rest.
//
//	app (stops-last) -> db; other
//	slinitctl start other; start app (slow); restart db;
//	start --pin app; app comes up
//	shutdown, other slow to stop        app still STARTED
func TestScenarioShutdownKeepsStopsLastWithStoppingDependency(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app", "other")
	db, app, other := sv[0], sv[1], sv[2]
	app.Record().AddDep(db, DepRegular)
	app.Record().Flags.StopsLast = true
	set.StartService(other)
	app.autoStart = false
	set.StartService(app)
	restartReq(set, db)
	set.StartServiceUnlessShuttingDown(app, true)
	startedNow(set, app)
	wantState(t, db, StateStopping)

	other.autoStop = false
	set.StopAllServices(ShutdownPoweroff)
	wantState(t, other, StateStopping)
	wantState(t, app, StateStarted)
	wantCounts(t, app, 1, 0)

	stoppedNow(set, other)
	for _, s := range sv {
		wantState(t, s, StateStopped)
	}
	wantActive(t, set, 0)
}

// A start that waited on a waits-for dependency, and was stopped while it
// waited, left the wait marked on the link: the dependency, pinned
// stopped, never started to clear it. Started again without it, the
// service skips the link it no longer holds (startCheckDependencies) —
// but the stale mark still counted as a wait, and the service stayed
// STARTING for good, its dependents with it.
//
//	slinitctl stop --pin db    mid -> db (waits-for), app -> mid, top -> db, app
//	slinitctl start top        fails on db; mid, app stopped while starting
//	slinitctl start --pin app  mid starts again, without db
func TestScenarioRestartSkipsStaleSoftDependencyWait(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "mid", "app", "top")
	db, mid, app, top := sv[0], sv[1], sv[2], sv[3]
	mid.Record().AddDep(db, DepWaitsFor)
	app.Record().AddDep(mid, DepRegular)
	top.Record().AddDep(db, DepRegular)
	top.Record().AddDep(app, DepRegular)
	mid.autoStart, mid.autoStop = false, false
	app.autoStop = false
	top.autoStart, top.autoStop = false, false
	set.ForceStopService(db)
	set.PinStopService(db)

	set.StartService(top)
	wantState(t, top, StateStopped)
	set.StartServiceUnlessShuttingDown(app, true)

	wantState(t, app, StateStopping)
	mid.autoStart, mid.autoStop = true, true
	app.autoStop = true
	stoppedNow(set, app) // mid, waiting for app, then stops too
	wantState(t, mid, StateStarted)
	wantState(t, app, StateStarted)
	wantState(t, db, StateStopped)
}

// A restart of a service ordered after another (after:) waits for it
// when it is STARTING, as a first start does. The restart's start
// skipped every soft link it does not hold, and an ordering edge is
// never held, so it was brought up while the service it is ordered
// after was still starting.
//
//	app after: db
//	slinitctl restart app   app slow to stop
//	slinitctl start db      db slow to start
//	app's stop ends         app waits for db, then starts
func TestScenarioRestartWaitsForStartingOrderingTarget(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	app.Record().AddDep(db, DepAfter)
	db.autoStart = false
	set.StartService(app)
	app.autoStop = false
	restartReq(set, app)
	wantState(t, app, StateStopping)
	set.StartService(db)
	wantState(t, db, StateStarting)

	stoppedNow(set, app)
	wantState(t, app, StateStarting)
	wantCounts(t, app, 1, 1)

	startedNow(set, db)
	wantState(t, app, StateStarted)
	wantCounts(t, app, 2, 1)
}

// A dependency stopped for good while a dependent pinned started still
// holds it, and the dependent started again (still STARTING, its stop
// refused by the pin): doStart's STARTING branch takes the start back
// and requires its dependencies again, but skipped one already held, so
// the dependency, STOPPED and wanting to stay so, was never asked to
// start again, and the dependent waited for it after every pin had
// gone, until the shutdown (model check seed 217927). rewantHeld asks
// for it again.
//
//	slinitctl stop db               db slow to stop
//	slinitctl start --pin app       app -> db: db's stop cannot be taken back
//	db stops, restart-delay armed   (it is wanted again)
//	slinitctl stop --pin db         put off by app's pin
//	restart-delay ends              not restarted; app told to stop, pinned
//	slinitctl start --pin app       app wants db again
//	slinitctl unpin db; unpin app   app STARTING for good
func TestScenarioPinnedDependentRestartAfterHeldDependencyStopped(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	app.Record().AddDep(db, DepRegular)
	db.delayRestart = true
	set.StartService(db)
	db.autoStop = false
	set.StopService(db)
	set.StartServiceUnlessShuttingDown(app, true)
	wantState(t, db, StateStopping)
	wantState(t, app, StateStarting)

	stoppedNow(set, db)
	if !db.restartArmed {
		t.Fatalf("db not waiting out its restart-delay: %v", db.State())
	}
	set.StopService(db)
	set.PinStopService(db)
	db.fireRestartDelay()
	set.StartServiceUnlessShuttingDown(app, true)
	set.UnpinService(db)
	set.UnpinService(app)
	db.fireRestartDelay()

	for _, s := range sv {
		if st := s.State(); st == StateStarting || st == StateStopping {
			t.Errorf("%s %v after every pin has gone (db %v toward %v)", s.Name(), st, db.State(), db.TargetState())
		}
	}
}

// The shutdown of a pinned service with a hard dependent whose stop is
// held: the shutdown's unpin does not let the pinned service go down
// under the dependent; it goes once the dependent has stopped.
func TestScenarioShutdownOfPinnedServiceWaitsForStoppingDependent(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "base", "app")
	base, app := sv[0], sv[1]
	app.Record().AddDep(base, DepRegular)
	set.StartServiceUnlessShuttingDown(base, true)
	set.StartService(app)
	app.autoStop = false

	set.StopAllServices(ShutdownPoweroff)
	wantState(t, app, StateStopping)
	wantState(t, base, StateStopping)
	wantCounts(t, base, 1, 0)

	stoppedNow(set, app)
	wantState(t, base, StateStopped)
	wantCounts(t, base, 1, 1)
	wantActive(t, set, 0)
}

// --- wake and release during a restart ---

// A start that requires a dependency going down for good, but still
// held by a dependent on its way down (a wake gave it the hold), must
// start it again. Require started a dependency only when its count went
// from 0 to 1, so app counted itself in and waited, and db stopped once
// the other holder let go: app STARTING for good.
//
//	worker -> db, app -> db; worker slow to start
//	slinitctl start worker; slinitctl stop worker   worker to stop once up
//	slinitctl wake db                               hold for worker
//	slinitctl stop --force db                       db waits for worker
//	slinitctl start app                             app must get db back
func TestScenarioRequireStartsDependencyHeldOnItsWayDown(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "worker", "app")
	db, worker, app := sv[0], sv[1], sv[2]
	worker.Record().AddDep(db, DepRegular)
	app.Record().AddDep(db, DepRegular)
	worker.autoStart = false
	set.StartService(worker)
	set.StopService(worker)
	wantState(t, worker, StateStarting)
	set.WakeService(db)
	set.ForceStopService(db)
	set.StartService(app)

	worker.autoStart = true
	startedNow(set, worker)
	wantState(t, worker, StateStopped)
	wantState(t, db, StateStarted)
	wantState(t, app, StateStarted)
}

// The re-want of a held dependency leaves a `manual = yes` one alone, as
// Require does: only an explicit start brings it up. The wake scenario
// below with db manual: app's later start must wait for db, not start
// it.
func TestScenarioRewantLeavesManualDependencyStopped(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	app.Record().AddDep(db, DepRegular)
	db.Record().SetManualStart(true)
	set.StartService(db)
	app.autoStart, app.autoStop = false, false
	set.StartService(app)
	restartReq(set, db)
	if !set.WakeService(db) {
		t.Fatalf("wake refused")
	}
	set.StopService(db)
	startedNow(set, app)
	set.StartService(app)
	app.autoStart, app.autoStop = true, true
	stoppedNow(set, app)

	wantState(t, db, StateStopped)
	wantState(t, app, StateStarting)
	wantCounts(t, db, 1, 1)
}

// A wake that attaches a dependent on its way down: the stop half of
// `slinitctl restart db` told app, whose start cannot be interrupted, to
// stop once up, and a wake of db took a hold for app all the same (as
// dinit's does). db, stopped for good after, was still held by app, so
// when app was started again it did not ask for db again, and waited
// for it, STOPPED, for good. The start now asks again for a held hard
// dependency gone down for good (rewantHeld).
//
//	slinitctl start app       app -> db, app slow to start
//	slinitctl restart db      db waits in STOPPING; app to stop once up
//	slinitctl wake db         takes a hold for app, replies "woken"
//	slinitctl stop db
//	app comes up, stops       held up: app STOPPING
//	slinitctl start app       app restarts, and must start db
func TestScenarioStartAfterWakeOfStoppingDependencyStartsIt(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	app.Record().AddDep(db, DepRegular)
	app.autoStart, app.autoStop = false, false
	set.StartService(app)
	restartReq(set, db)
	wantState(t, db, StateStopping)
	if app.TargetState() != StateStopped {
		t.Fatalf("app target %v, want STOPPED", app.TargetState())
	}

	if !set.WakeService(db) {
		t.Errorf("wake refused with a STARTING dependent")
	}
	set.StopService(db)
	startedNow(set, app)
	wantState(t, app, StateStopping)
	set.StartService(app)
	app.autoStart, app.autoStop = true, true
	stoppedNow(set, app)

	wantState(t, db, StateStarted)
	wantState(t, app, StateStarted)
	wantActive(t, set, 2)
}

// dinit test_other5: a restart whose service is held only by a waits-for
// dependent is called off when the dependent stops in its stop phase,
// with a StartCancelled event, and no start follows. A wake afterwards
// finds no active dependent and starts nothing.
func TestScenarioDependentStopDuringRestartCancelsStartThenWakeRefused(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "s1", "s2")
	s1, s2 := sv[0], sv[1]
	s2.Record().AddDep(s1, DepWaitsFor)
	set.StartService(s2)
	ev := listen(s1)
	s1.autoStop = false

	set.WithGraphLock(func() {
		s1.Restart()
		set.processQueuesLocked()
	})
	if s1.State() != StateStopping || s1.TargetState() != StateStarted {
		t.Fatalf("want STOPPING toward STARTED, got %v toward %v", s1.State(), s1.TargetState())
	}
	set.StopService(s2)
	if s1.TargetState() != StateStopped {
		t.Errorf("target %v after the dependent stopped, want STOPPED", s1.TargetState())
	}
	if n := ev.count(EventStartCancelled); n != 1 {
		t.Errorf("StartCancelled events = %d, want 1", n)
	}
	stoppedNow(set, s1)
	wantState(t, s1, StateStopped)
	if n := ev.count(EventStarted); n != 0 {
		t.Errorf("restart went ahead with nothing wanting the service")
	}
	if set.WakeService(s1) {
		t.Errorf("wake succeeded with no active dependent")
	}
	wantState(t, s1, StateStopped)
	wantCounts(t, s1, 1, 1)
	wantActive(t, set, 0)
}

// A wake that arrives in the stop phase of a restart of a service its
// dependent already holds does not take a second hold: the restart
// happens once, and when the dependent stops the service is released
// and stops too.
func TestScenarioWakeDuringRestartTakesNoSecondHold(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "s1", "s2")
	s1, s2 := sv[0], sv[1]
	s2.Record().AddDep(s1, DepWaitsFor)
	set.StartService(s2)
	s1.autoStop = false
	before := s1.Record().RequiredBy()

	set.WithGraphLock(func() {
		s1.Restart()
		set.processQueuesLocked()
	})
	if !set.WakeService(s1) {
		t.Errorf("wake refused with an active dependent")
	}
	if got := s1.Record().RequiredBy(); got != before {
		t.Errorf("requiredBy %d after the wake, want %d", got, before)
	}
	stoppedNow(set, s1)
	wantState(t, s1, StateStarted)
	wantCounts(t, s1, 2, 1)

	s1.autoStop = true
	set.StopService(s2)
	wantState(t, s1, StateStopped)
	wantActive(t, set, 0)
}

// A release of a service that is mid-restart and explicitly started,
// with no dependent: the restart is called off, as a stop would.
func TestScenarioReleaseDuringRestartStopPhaseCancelsRestart(t *testing.T) {
	set, _ := newTestSet()
	s := addTestSvcs(t, set, "svc")[0]
	s.autoStop = false
	set.StartService(s)

	set.WithGraphLock(func() {
		s.Restart()
		set.processQueuesLocked()
	})
	set.ReleaseService(s)
	stoppedNow(set, s)
	wantState(t, s, StateStopped)
	wantCounts(t, s, 1, 1)
	wantActive(t, set, 0)
}

// A start that requires a dependency still STARTING but already told to
// stop (its start cannot be interrupted) wants it up again. Before, Require
// acted only on a STOPPED or STOPPING dependency: db kept desired STOPPED,
// stopped itself once up, and took app with it: the second `slinitctl start
// app` was lost, both ended STOPPED.
//
//	slinitctl start app       app -> db, db slow to start
//	slinitctl stop app        app (waiting for db) stops; db to stop once up
//	slinitctl start app       requires db again
//	db comes up               must stay up; app starts
func TestScenarioRequireRewantsStartingDependencyToldToStop(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	app.Record().AddDep(db, DepRegular)
	db.autoStart = false
	set.StartService(app)
	wantState(t, db, StateStarting)
	wantState(t, app, StateStarting)
	set.StopService(app)
	wantState(t, app, StateStopped)
	wantState(t, db, StateStarting)
	if db.TargetState() != StateStopped {
		t.Fatalf("db target %v, want STOPPED", db.TargetState())
	}
	appEv := listen(app)
	set.StartService(app)
	if db.TargetState() != StateStarted {
		t.Errorf("db target %v after app's start, want STARTED", db.TargetState())
	}

	startedNow(set, db)
	wantState(t, db, StateStarted)
	wantState(t, app, StateStarted)
	wantCounts(t, db, 1, 0)
	wantActive(t, set, 2)
	if n := appEv.count(EventStarted); n != 1 {
		t.Errorf("app Started events = %d, want 1", n)
	}
}

// A stop of a service whose start cannot be interrupted puts the stop
// off: the service keeps starting. It broke the ordering links of its
// dependents all the same (stopDependents runs before doStop knows the
// start goes on), so a service ordered `after` it was brought up while
// it was still STARTING; when the stop was the first half of a restart,
// or a start or wake took it back, it came up afterwards toward STARTED
// with the order already broken (model check MC_ORDER=1, seeds 4005,
// 10826, 14083, 14921, 18457). dinit's do_stop breaks soft links first
// too.
//
//	slinitctl start db        db slow to start, its start uninterruptible
//	slinitctl start app       app `after = db`: waits for db
//	slinitctl restart db      db keeps starting (the restart is one start)
//	                          app must still wait for db
func TestScenarioRestartOfStartingServiceKeepsOrderingWait(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "app")
	db, app := sv[0], sv[1]
	app.Record().AddDep(db, DepAfter)
	db.autoStart = false
	set.StartService(db)
	set.StartService(app)
	wantState(t, app, StateStarting)
	wantCounts(t, app, 0, 0)

	restartReq(set, db)
	wantState(t, db, StateStarting)
	wantState(t, app, StateStarting)
	wantCounts(t, app, 0, 0)

	startedNow(set, db)
	wantState(t, db, StateStarted)
	wantState(t, app, StateStarted)
	wantCounts(t, app, 1, 0)
	wantCounts(t, db, 1, 0)
}

// Model seed 452434 (liveness, excused in lostEvent): a service held
// STARTING by a dependent's start pin, told to stop, whose milestone
// dependency then stops for good under it.
//
//	slinitctl stop --pin mid      mid -> db milestone, top -> mid regular
//	slinitctl start --pin top     refused start (mid pinned stopped), but
//	                              the pin stays: mid dependency-pinned
//	slinitctl unpin mid
//	slinitctl start mid           mid waits for db; db slow, uninterruptible
//	slinitctl stop db             db goes on starting; mid told to stop,
//	                              but its dependency pin puts the stop off
//	db comes up, stops            mid: STARTING, desired STOPPED, waiting
//	                              for a db that is STOPPED for good
//
// mid stays STARTING (and a `slinitctl start mid` client waiting for it
// gets no answer) until top is unpinned (`slinitctl unpin top`, or the
// shutdown's unpin), when doStop runs and mid stops; no count is wrong,
// and the liveness pass after unpin is clean. Root cause: doStop returns
// at once for a start-pinned service (record.go doStop, first lines), so
// the propStop db's stop sent mid is dropped while mid is
// dependency-pinned, and db's Stopped fails waiting dependents only when
// it is pinned stopped or out of restarts (Stopped, the
// cancelDependentsStart calls), not for a plain stop. dinit does the same
// (do_stop returns on pinned_started; pin_start keeps the pin of a
// refused start). The pin itself comes from a dependent that never
// started: a `start --pin` whose start was refused keeps its pin
// (StartServiceUnlessShuttingDown pins after the start whatever it did).
// Not fixed: either change (fail mid's start under its pin, or not
// propagate a pin from a STOPPED service) changes what a pin means.
func TestScenarioDeptPinnedStartingWithMilestoneStoppedForGood(t *testing.T) {
	t.Skip("seed 452434: held by the dependent's pin until it is unpinned; analysis above, not fixed")
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "db", "mid", "top")
	db, mid, top := sv[0], sv[1], sv[2]
	mid.Record().AddDep(db, DepMilestone)
	top.Record().AddDep(mid, DepRegular)
	db.autoStart = false
	set.PinStopService(mid)
	set.StartServiceUnlessShuttingDown(top, true)
	wantState(t, top, StateStopped)
	set.UnpinService(mid)
	set.StartService(mid)
	wantState(t, mid, StateStarting)
	set.StopService(db)
	wantState(t, db, StateStarting)
	startedNow(set, db)
	wantState(t, db, StateStopped)
	wantState(t, mid, StateStopped)
}

// A stop asked of the dependency itself while it is STARTING (its start
// cannot be interrupted) stands against a dependent's later start, as
// it did before the re-want of a released dependency: only a desired
// STOPPED its dependents' release left is taken back (releasedStop).
// db comes up, stops, and the stop client hears Stopped (nothing
// cancelled); app's start is cancelled. Same with --pin and --force,
// with no stray event.
//
//	slinitctl start app       app -> db, db slow to start
//	slinitctl stop db         (or stop --pin db, or stop --force db)
//	slinitctl start app
//	db comes up               and stops
func TestScenarioAskedStopOfStartingDependencyStandsAgainstStart(t *testing.T) {
	for _, mode := range []string{"stop", "stop --pin", "stop --force"} {
		t.Run(mode, func(t *testing.T) {
			set, _ := newTestSet()
			sv := addTestSvcs(t, set, "db", "app")
			db, app := sv[0], sv[1]
			app.Record().AddDep(db, DepRegular)
			db.autoStart = false
			set.StartService(app)
			dbEv, appEv := listen(db), listen(app)
			switch mode {
			case "stop":
				set.StopService(db)
			case "stop --pin":
				set.StopService(db)
				set.PinStopService(db)
			case "stop --force":
				set.ForceStopService(db)
			}
			wantState(t, db, StateStarting)
			set.StartService(app)
			if db.TargetState() != StateStopped {
				t.Errorf("db target %v after app's start, want STOPPED (the stop stands)", db.TargetState())
			}

			startedNow(set, db)
			wantState(t, db, StateStopped)
			wantState(t, app, StateStopped)
			wantCounts(t, db, 1, 1)
			wantCounts(t, app, 0, 2)
			wantActive(t, set, 0)
			want := []ServiceEvent{EventStarted, EventStopped}
			if len(dbEv.events) != len(want) || dbEv.events[0] != want[0] || dbEv.events[1] != want[1] {
				t.Errorf("db events %v, want %v (the stop client hears Stopped)", dbEv.events, want)
			}
			if n := appEv.count(EventStartCancelled); n != 2 {
				t.Errorf("app StartCancelled events = %d, want 2 (%v)", n, appEv.events)
			}
		})
	}
}

// A stop propagated from the dependency's own dependency stands too:
// lib stopped while db, which needs it, is STARTING; a new dependent's
// start does not take db's stop back.
func TestScenarioPropagatedStopOfStartingDependencyStands(t *testing.T) {
	set, _ := newTestSet()
	sv := addTestSvcs(t, set, "lib", "db", "app", "app2")
	lib, db, app, app2 := sv[0], sv[1], sv[2], sv[3]
	db.Record().AddDep(lib, DepRegular)
	app.Record().AddDep(db, DepRegular)
	app2.Record().AddDep(db, DepRegular)
	db.autoStart = false
	set.StartService(app)
	set.StopService(lib)
	wantState(t, db, StateStarting)
	set.StartService(app2)
	if db.TargetState() != StateStopped {
		t.Errorf("db target %v after app2's start, want STOPPED", db.TargetState())
	}
	startedNow(set, db)
	wantState(t, db, StateStopped)
	wantState(t, lib, StateStopped)
	wantCounts(t, db, 1, 1)
	wantActive(t, set, 0)
}
