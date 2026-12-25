package service

import (
	"context"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// stuckCommands has every command with "stuck" among its arguments stay in
// the kernel until the test ends, whatever kills it, and returns the count
// of those that were started.
func stuckCommands(t *testing.T) (started func() int) {
	t.Helper()
	hold, begun := make(chan struct{}), make(chan struct{}, 1000)
	run := func(cmd *exec.Cmd) error {
		if !slices.ContainsFunc(cmd.Args, func(a string) bool { return strings.Contains(a, "stuck") }) {
			return process.RunAdhoc(cmd)
		}
		begun <- struct{}{}
		<-hold
		return errors.New("ended at last")
	}
	hookRun.Store(&run)
	grace := hookKillGrace.Load()
	hookKillGrace.Store(time.Millisecond)
	t.Cleanup(func() {
		close(hold)
		hookRun.Store(nil)
		hookKillGrace.Store(grace)
	})
	return func() int { return len(begun) }
}

// A hook that no kill ends, as it is stuck in the kernel, kept its service in
// STARTING or STOPPING for good, past hook-timeout and past every stop.
func TestAHookNoKillEndsDoesNotHoldItsService(t *testing.T) {
	stuck := []string{"/bin/sh", "stuck"}
	for name, c := range map[string]struct {
		set   func(s *ProcessService)
		start ServiceState // where the start gets to
	}{
		"pre-start-command": {func(s *ProcessService) { s.SetPreStartCommand(stuck) }, StateStopped},
		"env-generator":     {func(s *ProcessService) { s.SetEnvGenerator("/bin/stuck") }, StateStarted},
		"pre-stop-hook":     {func(s *ProcessService) { s.SetPreStopHook(stuck) }, StateStarted},
		"control-command":   {func(s *ProcessService) { s.SetControlCommands(map[string][]string{"TERM": stuck}) }, StateStarted},
		"finish-command":    {func(s *ProcessService) { s.SetFinishCommand(stuck) }, StateStarted},
	} {
		t.Run(name, func(t *testing.T) {
			started := stuckCommands(t)
			set, _ := newTestSet()
			web := sleeper(set, "web")
			web.SetHookTimeout(20 * time.Millisecond)
			web.SetStopTimeout(100 * time.Millisecond)
			c.set(web)
			set.StartService(web)
			awaitState(t, web, c.start)
			set.StopService(web)
			awaitState(t, web, StateStopped)
			if started() == 0 {
				t.Error("setup: the hook did not run")
			}
		})
	}
}

// A stop is not held up by one either, which it kills before its time limit.
func TestAStopLeavesAStuckPreStartBehind(t *testing.T) {
	started := stuckCommands(t)
	set, _ := newTestSet()
	web := sleeper(set, "web")
	web.SetHookTimeout(time.Hour)
	web.SetPreStartCommand([]string{"/bin/sh", "stuck"})
	set.StartService(web)
	for end := time.Now().Add(20 * time.Second); started() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("setup: the hook did not run")
		}
	}
	set.StopService(web)
	awaitState(t, web, StateStopped)
}

func TestAnExecConditionNoKillEnds(t *testing.T) {
	stuckCommands(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan bool, 1)
	go func() {
		ok, _ := checkExecConditionCtx(ctx, "stuck", nil)
		done <- ok
	}()
	select {
	case ok := <-done:
		if ok {
			t.Error("a condition that did not end holds")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still waiting for it")
	}
}

// A ready-check stuck so is left behind with the start, and until then there
// is one of them, not one more for each attempt.
func TestAReadyCheckNoKillEnds(t *testing.T) {
	started := stuckCommands(t)
	old := readyCheckAttemptTimeout.Load()
	readyCheckAttemptTimeout.Store(5 * time.Millisecond)
	defer readyCheckAttemptTimeout.Store(old)
	set, _ := newTestSet()
	web := sleeper(set, "web")
	web.SetReadyCheckCommand([]string{"/bin/sh", "stuck"}, 5*time.Millisecond)
	web.SetStartTimeout(300 * time.Millisecond)
	set.StartService(web)
	awaitState(t, web, StateStopped)
	if n := started(); n != 1 {
		t.Errorf("%d checks were started beside each other, want 1", n)
	}
}

func TestLeftBehindRunsAgainOnceEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var l leftBehind
	hold := make(chan struct{})
	first := make(chan error, 1)
	go func() { first <- l.run(ctx, time.Millisecond, func() error { <-hold; return nil }) }()
	select {
	case err := <-first:
		if !errors.Is(err, process.ErrUnkillable) {
			t.Fatalf("run that does not end: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("still waiting for a run that does not end")
	}
	if err := l.run(ctx, time.Minute, func() error { t.Error("run beside the one left behind"); return nil }); !errors.Is(err, errLeftBehind) {
		t.Errorf("run beside it: %v, want errLeftBehind", err)
	}
	ended := l.runs[0]
	close(hold)
	<-ended
	if err := l.run(ctx, time.Minute, func() error { return nil }); err != nil {
		t.Errorf("run after it ended: %v", err)
	}
}

// The health check counts each one as failed. With too many of them stuck no
// other is run, which says nothing about the service, or about its next run.
func TestAHealthCheckNoKillEnds(t *testing.T) {
	stuckCommands(t)
	n := make(chan struct{}, 1000)
	hold := make(chan struct{})
	var over atomic.Bool
	swapVar(t, &runHealthCheck, func(*exec.Cmd) error {
		n <- struct{}{}
		if !over.Load() {
			<-hold
		}
		return nil
	})
	set, _ := newTestSet()
	limit, unhealthy := maxHooksLeft+1, 0
	hc := NewHealthChecker(sleeper(set, "web"), []string{"/bin/sh"}, 10*time.Millisecond, 0, limit, nil, set.logger,
		func() { unhealthy++ })
	for i := range maxHooksLeft + 3 {
		if !hc.checkOnce(context.Background()) {
			t.Fatal("the checks end")
		}
		want := min(i+1, maxHooksLeft)
		if f := hc.ConsecutiveFailures(); f != want || len(n) != want {
			t.Fatalf("%d failures with %d checks run, want %d of each", f, len(n), want)
		}
	}
	two := NewHealthChecker(sleeper(set, "db"), []string{"/bin/sh"}, 10*time.Millisecond, 0, 2, nil, set.logger,
		func() { unhealthy++ })
	if !two.checkOnce(context.Background()) || two.checkOnce(context.Background()) || unhealthy != 1 {
		t.Errorf("found unhealthy %d times, want once, at the second check", unhealthy)
	}
	over.Store(true)
	close(hold)
	waitUntil(t, "a check that passes", func() bool {
		return hc.checkOnce(context.Background()) && hc.ConsecutiveFailures() == 0
	})
}

// A cron-command stuck so holds a stop no longer than its two graces.
func TestACronCommandNoKillEnds(t *testing.T) {
	stuckCommands(t)
	oldWait, oldGrace := cronStopWait.Load(), cronStopGrace.Load()
	cronStopWait.Store(time.Millisecond)
	cronStopGrace.Store(time.Millisecond)
	defer func() { cronStopWait.Store(oldWait); cronStopGrace.Store(oldGrace) }()
	begun := make(chan struct{}, 1000)
	hold := make(chan struct{})
	defer close(hold)
	swapVar(t, &runCronCommand, func(*exec.Cmd, func(int)) error { begun <- struct{}{}; <-hold; return nil })
	set, _ := newTestSet()
	web := sleeper(set, "web")
	web.SetCronConfig([]string{"/bin/sh"}, time.Hour, 0, "")
	set.StartService(web)
	select {
	case <-begun:
	case <-time.After(20 * time.Second):
		t.Fatal("setup: the cron-command did not run")
	}
	set.StopService(web)
	awaitState(t, web, StateStopped)
}

// Started again and again, a service has some runs of a hook left behind, not
// one more, with its descriptors, for each start.
func TestHooksLeftBehindAreBounded(t *testing.T) {
	stuck := []string{"/bin/sh", "stuck"}
	for name, c := range map[string]struct {
		set   func(s *ProcessService)
		start ServiceState // where the start gets to
	}{
		"pre-start-command": {func(s *ProcessService) { s.SetPreStartCommand(stuck) }, StateStopped},
		"env-generator":     {func(s *ProcessService) { s.SetEnvGenerator("/bin/stuck") }, StateStarted},
		"exec-condition": {func(s *ProcessService) {
			s.SetPredicates([]Predicate{{Kind: PredExecCondition, Param: "stuck", IsAssert: true}})
		}, StateStopped},
		"post-start-command": {func(s *ProcessService) { s.SetPostStartCommand(stuck) }, StateStarted},
		"pre-stop-hook":      {func(s *ProcessService) { s.SetPreStopHook(stuck) }, StateStarted},
		"control-command":    {func(s *ProcessService) { s.SetControlCommands(map[string][]string{"TERM": stuck}) }, StateStarted},
		"finish-command":     {func(s *ProcessService) { s.SetFinishCommand(stuck) }, StateStarted},
	} {
		t.Run(name, func(t *testing.T) {
			started := stuckCommands(t)
			set, _ := newTestSet()
			web := sleeper(set, "web")
			web.SetHookTimeout(20 * time.Millisecond)
			web.SetStopTimeout(100 * time.Millisecond)
			c.set(web)
			for i := range maxHooksLeft + 2 {
				gen := web.startGen.Load()
				set.StartService(web)
				waitUntil(t, "the start", func() (is bool) {
					set.WithGraphLock(func() { is = web.startGen.Load() != gen && web.State() == c.start })
					// Its time limit is fixed, and long: the stop ends it.
					is = is || name == "exec-condition" && started() > i
					return is
				})
				if name == "post-start-command" {
					waitUntil(t, "the hook's end", func() bool {
						select {
						case <-web.postStartDone:
							return true
						default:
							return false
						}
					})
				}
				set.StopService(web)
				awaitState(t, web, StateStopped)
			}
			if n := started(); n != maxHooksLeft {
				t.Errorf("%d runs beside each other, want %d", n, maxHooksLeft)
			}
		})
	}
}

// What held a hook may be over while its run still does not end, and the
// command may be another one: the hook runs again then.
func TestAHookRunsBesideOneLeftBehind(t *testing.T) {
	started := stuckCommands(t)
	set, _ := newTestSet()
	web := sleeper(set, "web")
	web.SetHookTimeout(20 * time.Millisecond)
	stuck := *hookRun.Load()
	var over atomic.Bool
	run := func(cmd *exec.Cmd) error {
		if over.Load() {
			return process.RunAdhoc(cmd)
		}
		return stuck(cmd)
	}
	hookRun.Store(&run)
	web.SetPreStartCommand([]string{"/bin/sh", "-c", ": stuck"})
	set.StartService(web)
	awaitState(t, web, StateStopped)
	if started() != 1 {
		t.Fatal("setup: the hook did not run")
	}
	over.Store(true)
	web.SetHookTimeout(time.Minute)
	set.StartService(web)
	awaitState(t, web, StateStarted)
	set.StopService(web)
	awaitState(t, web, StateStopped)

	rec := web.Record()
	for range maxHooksLeft {
		l := rec.leftHook("x", "a", "b")
		l.runs = append(l.runs, make(chan struct{}))
	}
	if !rec.leftHook("x", "a", "b").stuck() || rec.leftHook("x", "a").stuck() || rec.leftHook("y", "a", "b").stuck() {
		t.Error("the account is not that of the hook and its command")
	}
}

// Neither a stop nor a start waits, with the lock held, for a command that
// was killed and does not end.
func TestAStuckCommandIsNotWaitedForUnderTheLock(t *testing.T) {
	quick := func(t *testing.T, what string, do func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { do(); close(done) }()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatalf("%s waits for the command", what)
		}
	}
	t.Run("health check", func(t *testing.T) {
		started := stuckCommands(t)
		hookKillGrace.Store(time.Hour)
		set, _ := newTestSet()
		web := sleeper(set, "web")
		web.SetHealthCheck([]string{"/bin/false"}, time.Hour, 0, 0, []string{"/bin/sh", "stuck"})
		set.StartService(web)
		waitUntil(t, "the unhealthy-command", func() bool { return started() == 1 })
		quick(t, "the stop", func() { set.StopService(web) })
		awaitState(t, web, StateStopped)
		quick(t, "the next start", func() { set.StartService(web) })
		awaitState(t, web, StateStarted)
		quick(t, "the last stop", func() { set.StopService(web) })
		awaitState(t, web, StateStopped)
	})
	t.Run("post-start-command", func(t *testing.T) {
		started := stuckCommands(t)
		hookKillGrace.Store(time.Hour)
		set, _ := newTestSet()
		web := sleeper(set, "web")
		web.SetPostStartCommand([]string{"/bin/sh", "stuck"})
		set.StartService(web)
		waitUntil(t, "the hook", func() bool { return started() == 1 })
		quick(t, "the stop", func() { set.StopService(web) })
		awaitState(t, web, StateStopped)
		quick(t, "the next start", func() { set.StartService(web) })
		awaitState(t, web, StateStarted)
		quick(t, "the last stop", func() { set.StopService(web) })
		awaitState(t, web, StateStopped)
	})
}

// A checker that is started again while its loop still ends goes on after it.
func TestHealthCheckerStartedWhileItStops(t *testing.T) {
	begun, hold := make(chan struct{}, 1000), make(chan struct{})
	swapVar(t, &runHealthCheck, func(*exec.Cmd) error { begun <- struct{}{}; <-hold; return nil })
	set, _ := newTestSet()
	hc := NewHealthChecker(sleeper(set, "web"), []string{"/bin/true"}, 5*time.Millisecond, 0, 1, nil, set.logger, nil)
	hc.Start()
	<-begun
	hc.Stop()
	if hc.running() {
		t.Error("running after a Stop")
	}
	hc.Start()
	if !hc.running() {
		t.Error("not running, for a reload, after a Start")
	}
	close(hold)
	select {
	case <-begun:
	case <-time.After(20 * time.Second):
		t.Fatal("no check after the second start")
	}
	hc.Stop()
	hcWait(t, "the loop to end", func() bool {
		hc.mu.Lock()
		defer hc.mu.Unlock()
		return hc.cancel == nil
	})
}

func awaitState(t *testing.T, s Service, want ServiceState) {
	t.Helper()
	if got := waitState(t, s, want, 20*time.Second); got != want {
		t.Fatalf("%s is %v, want %v", s.Name(), got, want)
	}
}
