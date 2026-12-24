package service

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/nss"
)

// deadNSS has every look-up of a user or group wait until the test is over,
// as libc's does when the server behind it is gone. asked tells of each.
func deadNSS(t *testing.T) (asked chan string) {
	t.Helper()
	asked = make(chan string, 100)
	over := make(chan struct{})
	wait := func(name string) error {
		asked <- name
		<-over
		return errors.New("no answer")
	}
	dead := func(name string) (*user.User, error) { return nil, wait(name) }
	swapVar(t, &nss.LookupUser, dead)
	swapVar(t, &nss.LookupUserID, dead)
	swapVar(t, &nss.LookupGroup, func(name string) (*user.Group, error) { return nil, wait(name) })
	t.Cleanup(func() { close(over) })
	return asked
}

// nameServices is a service of each type that has a process, its command
// writing to ran, and the two that have none.
func nameServices(t *testing.T, set *ServiceSet, ran string) map[string]Service {
	cmd := []string{"/bin/sh", "-c", "id -u >> " + ran + "; exec sleep 60"}
	once := []string{"/bin/sh", "-c", "id -u >> " + ran}
	p := NewProcessService(set, "process")
	p.SetCommand(cmd)
	s := NewScriptedService(set, "scripted")
	s.SetStartCommand(once)
	s.SetStopCommand(once)
	b := NewBGProcessService(set, "bgprocess")
	pidFile := filepath.Join(t.TempDir(), "pid")
	b.SetCommand([]string{"/bin/sh", "-c", "id -u >> " + ran + "; sleep 60 >/dev/null 2>&1 & echo $! > " + pidFile})
	b.SetPIDFile(pidFile)
	b.SetStopCommand([]string{"/bin/sh", "-c", "id -u >> " + ran + "; kill $(cat " + pidFile + ")"})
	tr := NewTriggeredService(set, "triggered")
	tr.SetTrigger(true)
	m := map[string]Service{"process": p, "scripted": s, "bgprocess": b,
		"internal": NewInternalService(set, "internal"), "triggered": tr}
	for _, svc := range m {
		set.AddService(svc)
	}
	return m
}

func addPredicate(s Service, p Predicate) {
	s.Record().SetPredicates(append(s.Record().Predicates(), p))
}

// With a user database that does not answer, a start that has to look a name
// up holds up nobody else: others start and stop, its status is told, it
// cannot be reloaded or unloaded, and a stop ends the wait. Nothing runs,
// not even the stop-command, and libc is asked once whatever the starts.
func TestNameLookupsAreOffTheLock(t *testing.T) {
	for name, set1 := range map[string]func(Service, string){
		"run-as user":    func(s Service, n string) { s.Record().SetRunAsSpec(n, false) },
		"run-as group":   func(s Service, n string) { s.Record().SetRunAsSpec("1:"+n, false) },
		"run-as, groups": func(s Service, n string) { s.Record().SetGroupSpecs([]string{"7", n}, false) },
		"run-as number":  func(s Service, n string) { s.Record().SetRunAsSpec(strconv.Itoa(100000+len(n)), false) },
		"condition-user": func(s Service, n string) { addPredicate(s, Predicate{Kind: PredUser, Param: n}) },
		"assert-group":   func(s Service, n string) { addPredicate(s, Predicate{Kind: PredGroup, Param: n, IsAssert: true}) },
		"exec and a name": func(s Service, n string) {
			addPredicate(s, Predicate{Kind: PredExecCondition, Param: "/bin/true"})
			addPredicate(s, Predicate{Kind: PredUser, Param: n})
		},
	} {
		for _, typ := range []string{"process", "scripted", "bgprocess", "internal", "triggered"} {
			if strings.HasPrefix(name, "run-as") && (typ == "internal" || typ == "triggered") {
				continue // the loader gives them none
			}
			t.Run(name+"/"+typ, func(t *testing.T) {
				asked := deadNSS(t)
				ran := filepath.Join(t.TempDir(), "ran")
				set, _ := newTestSet()
				s := nameServices(t, set, ran)[typ]
				set1(s, "slinit-test-"+typ)
				other := NewInternalService(set, "other")
				set.AddService(other)

				for round := range 2 {
					go set.StartService(s)
					if round == 0 {
						select {
						case <-asked:
						case <-time.After(20 * time.Second):
							t.Fatal("no look-up")
						}
					}
					free := make(chan struct{})
					go func() {
						set.StartService(other)
						set.StopService(other)
						close(free)
					}()
					select {
					case <-free:
					case <-time.After(10 * time.Second):
						t.Fatal("nothing else starts or stops during the look-up")
					}
					waitUntil(t, "the look-up", func() bool {
						busy := false
						set.WithGraphLock(func() { busy = stateHookBusy(s) && s.State() == StateStarting })
						return busy
					})
					set.WithGraphLock(func() {
						if h := s.(interface{ RunningStateHook() string }).RunningStateHook(); h != hookNames.String() {
							t.Errorf("hook %q", h)
						}
						if tr, ok := s.(*TriggeredService); ok {
							tr.SetTrigger(true) // latches
						}
						if s.State() != StateStarting {
							t.Errorf("%v during the look-up", s.State())
						}
					})
					if set.UnloadService(s); set.FindService(s.Name(), false) == nil {
						t.Error("unloaded during the look-up")
					}
					set.StopService(s)
					if st := waitState(t, s, StateStopped, 10*time.Second); st != StateStopped {
						t.Fatalf("%v: the stop waits for the look-up", st)
					}
				}
				if n := len(asked); n != 0 {
					t.Errorf("%d more look-ups of the name", n)
				}
				if b, err := os.ReadFile(ran); err == nil {
					t.Errorf("a command ran, as %q", b)
				}
			})
		}
	}
}

// An exec-condition is evaluated off the lock by every type: while its command
// runs others start and stop, and a stop of the service ends it, command and
// all. The service's own commands do not run.
func TestExecConditionIsOffTheLock(t *testing.T) {
	for _, typ := range []string{"process", "scripted", "bgprocess", "internal", "triggered"} {
		t.Run(typ, func(t *testing.T) {
			dir := t.TempDir()
			ran, pidFile := filepath.Join(dir, "ran"), filepath.Join(dir, "cond")
			set, _ := newTestSet()
			s := nameServices(t, set, ran)[typ]
			addPredicate(s, Predicate{Kind: PredExecCondition,
				Param: "echo $$ > " + pidFile + ".new; mv " + pidFile + ".new " + pidFile + "; exec sleep 600"})
			other := NewInternalService(set, "other")
			set.AddService(other)
			begun := make(chan struct{})
			go func() { set.StartService(s); close(begun) }()
			waitUntil(t, "the command", func() bool { _, err := os.Stat(pidFile); return err == nil })
			free := make(chan struct{})
			go func() {
				<-begun
				set.StartService(other)
				set.StopService(other)
				close(free)
			}()
			select {
			case <-free:
			case <-time.After(5 * time.Second): // half of the condition's own limit
				t.Fatal("nothing else starts or stops while the condition runs")
			}
			set.WithGraphLock(func() {
				if tr, ok := s.(*TriggeredService); ok {
					tr.SetTrigger(true) // latches
				}
				if h := s.(interface{ RunningStateHook() string }).RunningStateHook(); h != hookExecCondition.String() || s.State() != StateStarting {
					t.Errorf("%v, hook %q", s.State(), h)
				}
			})
			set.StopService(s)
			if st := waitState(t, s, StateStopped, 5*time.Second); st != StateStopped {
				t.Errorf("%v: the stop waits for the condition", st)
			}
			b, _ := os.ReadFile(pidFile)
			pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			waitUntil(t, "the end of the command", func() bool { return syscall.Kill(pid, 0) != nil })
			if b, err := os.ReadFile(ran); err == nil {
				t.Errorf("a command ran, as %q", b)
			}
		})
	}
}

// The verdict of an exec-condition is the one it had, for every type, and its
// command has the service's environment and directory.
func TestExecConditionVerdict(t *testing.T) {
	for _, typ := range []string{"process", "scripted", "bgprocess", "internal", "triggered"} {
		for _, c := range []struct {
			name             string
			p                Predicate
			started, skipped bool
		}{
			{"holds", Predicate{Param: "true"}, true, false},
			{"skip", Predicate{Param: "false"}, true, true},
			{"assert", Predicate{Param: "false", IsAssert: true}, false, false},
			{"environment", Predicate{Param: `test "$COND_TEST" = x && test "$PWD" = /usr`}, true, false},
		} {
			t.Run(typ+"/"+c.name, func(t *testing.T) {
				if c.name == "environment" && (typ == "internal" || typ == "triggered") {
					t.Skip("has no environment of its own")
				}
				set, _ := newTestSet()
				s := nameServices(t, set, filepath.Join(t.TempDir(), "ran"))[typ]
				s.Record().SetEnvVar("COND_TEST", "x")
				if w, ok := s.(interface{ SetWorkingDir(string) }); ok {
					w.SetWorkingDir("/usr")
				}
				c.p.Kind = PredExecCondition
				addPredicate(s, c.p)
				set.StartService(s)
				want := StateStarted
				if !c.started {
					want = StateStopped
				}
				waitUntil(t, "the start", func() bool {
					done := false
					set.WithGraphLock(func() { done = !stateHookBusy(s) && s.State() != StateStarting })
					return done
				})
				if st := waitState(t, s, want, 10*time.Second); st != want || s.Record().WasStartSkipped() != c.skipped {
					t.Errorf("%v, skipped %v", st, s.Record().WasStartSkipped())
				}
				if want == StateStopped && !s.Record().IsFailed() {
					t.Error("not failed")
				}
				set.StopService(s)
				mustState(t, s, StateStopped, 20*time.Second)
			})
		}
	}
}

// The final kill of a shutdown ends the command of an exec-condition, and the
// start with it: the service is STOPPED, not skipped, and nothing of it ran.
func TestExecConditionFinalKill(t *testing.T) {
	for _, typ := range []string{"scripted", "bgprocess", "internal", "triggered"} {
		for _, assert := range []bool{false, true} {
			dir := t.TempDir()
			ran, begun := filepath.Join(dir, "ran"), filepath.Join(dir, "begun")
			set, _ := newTestSet()
			s := nameServices(t, set, ran)[typ]
			addPredicate(s, Predicate{Kind: PredExecCondition, IsAssert: assert, Param: "echo > " + begun + "; exec sleep 600"})
			set.StartService(s)
			waitUntil(t, "the command", func() bool { _, err := os.Stat(begun); return err == nil })
			set.KillActiveServices()
			waitUntil(t, "the end of the condition", func() bool {
				done := false
				set.WithGraphLock(func() { done = !stateHookBusy(s) && s.State() != StateStarting })
				return done
			})
			if st := waitState(t, s, StateStopped, 10*time.Second); st != StateStopped || s.Record().WasStartSkipped() {
				t.Errorf("%s, assert %v: %v, skipped %v", typ, assert, st, s.Record().WasStartSkipped())
			}
			if b, err := os.ReadFile(ran); err == nil {
				t.Errorf("%s, assert %v: a command ran, as %q", typ, assert, b)
			}
		}
	}
}

// With an exec-condition the other predicates count as without: one that asks
// about a service, and one that took a look-up, which is not made again.
func TestExecConditionWithOthers(t *testing.T) {
	var asked atomic.Int32
	swapVar(t, &nss.LookupUser, func(string) (*user.User, error) {
		asked.Add(1)
		return &user.User{Uid: strconv.Itoa(os.Geteuid())}, nil
	})
	for _, typ := range []string{"process", "scripted", "bgprocess", "internal", "triggered"} {
		for _, c := range []struct {
			p       Predicate
			skipped bool
			asks    int32
		}{
			{Predicate{Kind: PredServiceStarted, Param: "up"}, false, 0},
			{Predicate{Kind: PredServiceStarted, Param: "down"}, true, 0},
			{Predicate{Kind: PredUser, Param: "slinit-test-once"}, false, 1},
		} {
			set, _ := newTestSet()
			up := NewInternalService(set, "up")
			set.AddService(up)
			set.AddService(NewInternalService(set, "down"))
			set.StartService(up)
			s := nameServices(t, set, "/dev/null")[typ]
			addPredicate(s, Predicate{Kind: PredExecCondition, Param: "true"})
			addPredicate(s, c.p)
			asked.Store(0)
			set.StartService(s)
			if st := waitState(t, s, StateStarted, 10*time.Second); st != StateStarted || s.Record().WasStartSkipped() != c.skipped {
				t.Errorf("%s, %v: %v, skipped %v", typ, c.p, st, s.Record().WasStartSkipped())
			}
			if n := asked.Load(); n != c.asks {
				t.Errorf("%s, %v: asked %d times, want %d", typ, c.p, n, c.asks)
			}
			set.StopService(s)
			mustState(t, s, StateStopped, 20*time.Second)
		}
	}
}

// A look-up without an answer is given up, and the start with it: no command
// runs, the stop-command of a service without a start-command included.
func TestNameLookupLimitFailsTheStart(t *testing.T) {
	for _, typ := range []string{"process", "scripted", "bgprocess", "stop-command only",
		"process groups", "scripted groups", "bgprocess groups", "stop-command only groups"} {
		t.Run(typ, func(t *testing.T) {
			typ, groups := strings.CutSuffix(typ, " groups")
			deadNSS(t)
			swapVar(t, &nameLookupTimeout, 10*time.Millisecond)
			ran := filepath.Join(t.TempDir(), "ran")
			log := &fmtLogger{}
			set := NewServiceSet(log)
			svcs := nameServices(t, set, ran)
			s := svcs[typ]
			if s == nil {
				s = svcs["scripted"]
				s.(*ScriptedService).SetStartCommand(nil)
			}
			name := "slinit-test-limit-" + strings.Fields(typ)[0]
			if groups {
				s.Record().SetGroupSpecs([]string{name}, false)
			} else {
				s.Record().SetRunAsSpec(name, false)
			}
			set.StartService(s)
			waitUntil(t, "the failure", func() bool {
				failed := false
				set.WithGraphLock(func() { failed = s.Record().startFailed && s.State() == StateStopped })
				return failed
			})
			errs, _ := log.logged()
			if !strings.Contains(errs, "got no answer in time") || !strings.Contains(errs, "refusing to start") {
				t.Errorf("errors %q", errs)
			}
			if b, err := os.ReadFile(ran); err == nil {
				t.Errorf("a command ran, as %q", b)
			}
		})
	}
}

// Without an answer a condition does not hold, negated or not.
func TestNameLookupLimitSkips(t *testing.T) {
	for _, negate := range []bool{false, true} {
		deadNSS(t)
		swapVar(t, &nameLookupTimeout, 10*time.Millisecond)
		set, _ := newTestSet()
		s := nameServices(t, set, filepath.Join(t.TempDir(), "ran"))["process"]
		addPredicate(s, Predicate{Kind: PredUser, Param: "slinit-test-skip", Negate: negate})
		set.StartService(s)
		if st := waitState(t, s, StateStarted, 10*time.Second); st != StateStarted || !s.Record().WasStartSkipped() {
			t.Errorf("negate %v: %v, want skipped", negate, st)
		}
		set.StopService(s)
		mustState(t, s, StateStopped, 10*time.Second)
	}
}

// Nor does one hold when the database answers with an error; that there is no
// such user is an answer.
func TestNegatedConditionWithoutAnAnswer(t *testing.T) {
	var answer error
	swapVar(t, &nss.LookupUser, func(string) (*user.User, error) { return nil, answer })
	swapVar(t, &nss.LookupGroup, func(string) (*user.Group, error) { return nil, answer })
	for _, c := range []struct {
		err   error
		holds bool
	}{{errors.New("input/output error"), false}, {user.UnknownUserError("x"), true}, {user.UnknownGroupError("x"), true}} {
		answer = c.err
		for _, kind := range []PredicateKind{PredUser, PredGroup} {
			p := Predicate{Kind: kind, Param: "slinit-test-neg", Negate: true}
			if ok, why := p.Evaluate(); ok != c.holds {
				t.Errorf("%v, %v: %v (%s)", p, c.err, ok, why)
			}
			p.Negate = false
			if ok, _ := p.Evaluate(); ok {
				t.Errorf("%v, %v: holds", p, c.err)
			}
		}
	}
}

// Found, the start goes on with the answer: for every type, and again for a
// condition in each start.
func TestNameLookupFound(t *testing.T) {
	uid := strconv.Itoa(os.Geteuid())
	gid := strconv.Itoa(os.Getegid())
	swapVar(t, &nss.LookupUser, func(string) (*user.User, error) { return &user.User{Uid: uid, Gid: gid}, nil })
	for _, typ := range []string{"process", "scripted", "bgprocess", "internal", "triggered"} {
		t.Run(typ, func(t *testing.T) {
			ran := filepath.Join(t.TempDir(), "ran")
			set, log := newTestSet()
			s := nameServices(t, set, ran)[typ]
			addPredicate(s, Predicate{Kind: PredExecCondition, Param: "/bin/true"})
			addPredicate(s, Predicate{Kind: PredUser, Param: "slinit-test-me"})
			for range 2 {
				set.StartService(s)
				if st := waitState(t, s, StateStarted, 10*time.Second); st != StateStarted || s.Record().WasStartSkipped() {
					t.Fatalf("%v, skipped %v: %v", st, s.Record().WasStartSkipped(), log.errors)
				}
				set.StopService(s)
				if st := waitState(t, s, StateStopped, 20*time.Second); st != StateStopped {
					t.Fatalf("%v after the stop", st)
				}
			}
		})
	}
}

// The process takes the ids found. Root is needed to become another user.
func TestRunAsFoundAtStart(t *testing.T) {
	uid, gid := "12345", "23456"
	if os.Geteuid() != 0 {
		uid, gid = strconv.Itoa(os.Geteuid()), strconv.Itoa(os.Getegid())
	}
	swapVar(t, &nss.LookupUser, func(string) (*user.User, error) { return &user.User{Uid: uid, Gid: gid}, nil })
	set, _ := newTestSet()
	for typ, s := range nameServices(t, set, "/dev/null") {
		setter, ok := s.(interface{ effectiveRunAsUID() uint32 })
		if !ok {
			continue
		}
		s.Record().SetRunAsSpec("slinit-test-me", false)
		set.StartService(s)
		waitUntil(t, typ+" past the look-up", func() bool {
			done := false
			set.WithGraphLock(func() {
				done = !stateHookBusy(s) && strconv.Itoa(int(setter.effectiveRunAsUID())) == uid && s.Record().runAsSpec == ""
			})
			return done
		})
		set.StopService(s)
		mustState(t, s, StateStopped, 20*time.Second)
	}
}

// The same for supplementary-groups: the order is kept, and a group that does
// not exist is left out, as at load.
func TestGroupsFoundAtStart(t *testing.T) {
	swapVar(t, &nss.LookupGroup, func(name string) (*user.Group, error) {
		if name == "slinit-test-none" {
			return nil, user.UnknownGroupError(name)
		}
		return &user.Group{Gid: "39"}, nil
	})
	set, _ := newTestSet()
	for typ, s := range nameServices(t, set, "/dev/null") {
		var got *[]uint32
		switch s := s.(type) {
		case *ProcessService:
			got = &s.supplementaryGIDs
		case *ScriptedService:
			got = &s.supplementaryGIDs
		case *BGProcessService:
			got = &s.supplementaryGIDs
		default:
			continue
		}
		s.Record().SetGroupSpecs([]string{"4242", "slinit-test-none", "slinit-test-video", "39", "7"}, false)
		set.StartService(s)
		waitUntil(t, typ+" past the look-up", func() bool {
			done := false
			set.WithGraphLock(func() { done = !stateHookBusy(s) && !s.Record().IDsPending() })
			return done
		})
		set.WithGraphLock(func() {
			if !slices.Equal(*got, []uint32{4242, 39, 7}) {
				t.Errorf("%s: groups %v", typ, *got)
			}
		})
		set.StopService(s)
		mustState(t, s, StateStopped, 20*time.Second)
	}
}

// A bgprocess launched again within its run keeps the ids that are in force
// still, as a process does, and does not wait for a database that is gone; the
// next start asks it.
func TestBGProcessRecoveryKeepsTheIDs(t *testing.T) {
	deadNSS(t)
	set, _ := newTestSet()
	s := nameServices(t, set, "/dev/null")["bgprocess"].(*BGProcessService)
	s.SetSmoothRecovery(true)
	s.SetRestartDelay(0)
	set.StartService(s)
	if st := waitState(t, s, StateStarted, 10*time.Second); st != StateStarted {
		t.Fatal(st)
	}
	var pid int
	set.WithGraphLock(func() { // as a reload does
		pid = s.PID()
		s.Record().SetRunAsSpec("slinit-test-bgkept", true)
		s.Record().SetGroupSpecs([]string{"slinit-test-bgkept"}, true)
	})
	syscall.Kill(pid, syscall.SIGKILL)
	waitUntil(t, "the recovery", func() bool {
		n := 0
		set.WithGraphLock(func() { n = s.PID() })
		return n > 0 && n != pid && s.State() == StateStarted
	})
	set.StopService(s)
	mustState(t, s, StateStopped, 20*time.Second)
	set.StartService(s)
	if st := s.State(); st != StateStarting {
		t.Errorf("the next start: %v, want STARTING: it looks them up", st)
	}
	set.StopService(s)
	mustState(t, s, StateStopped, 20*time.Second)
}

// Where nothing needs a look-up, the start is made in the same step.
func TestNoNameNoLookup(t *testing.T) {
	asked := deadNSS(t)
	set, _ := newTestSet()
	s := nameServices(t, set, filepath.Join(t.TempDir(), "ran"))["process"]
	me := strconv.Itoa(os.Geteuid())
	s.Record().SetRunAsSpec("0:0", false) // slinit's own: needs no privilege
	for _, p := range []Predicate{{Kind: PredUser, Param: me}, {Kind: PredUser, Param: "uid:" + me},
		{Kind: PredUser, Param: "root", Trigger: true}, {Kind: PredGroup, Param: "gid:" + strconv.Itoa(os.Getegid()), Trigger: true}} {
		addPredicate(s, p)
	}
	set.StartService(s)
	if s.State() != StateStarted || s.Record().WasStartSkipped() {
		t.Errorf("%v, skipped %v", s.State(), s.Record().WasStartSkipped())
	}
	set.StopService(s)
	mustState(t, s, StateStopped, 10*time.Second)
	if len(asked) != 0 {
		t.Errorf("looked up %q", <-asked)
	}
}

// A daemon launched again in place (smooth recovery) has its condition's
// name looked up the same way; the service is STARTED meanwhile.
func TestNameLookupInRecovery(t *testing.T) {
	for _, stop := range []bool{false, true} {
		uid := strconv.Itoa(os.Geteuid())
		swapVar(t, &nss.LookupUser, func(string) (*user.User, error) { return &user.User{Uid: uid, Gid: uid}, nil })
		set, _ := newTestSet()
		b := nameServices(t, set, "/dev/null")["bgprocess"].(*BGProcessService)
		b.SetStopCommand(nil)
		b.SetSmoothRecovery(true)
		b.SetRestartDelay(0)
		addPredicate(b, Predicate{Kind: PredUser, Param: "slinit-test-recovery"})
		set.StartService(b)
		if st := waitState(t, b, StateStarted, 10*time.Second); st != StateStarted {
			t.Fatal(st)
		}
		pid := b.PID()
		answer, asked := make(chan struct{}), make(chan struct{}, 10)
		set.WithGraphLock(func() { // as the hook is started
			nss.LookupUser = func(string) (*user.User, error) {
				asked <- struct{}{}
				<-answer
				return &user.User{Uid: uid, Gid: uid}, nil
			}
		})
		killFunc(pid, 9)
		select {
		case <-asked:
		case <-time.After(20 * time.Second):
			t.Fatal("no look-up")
		}
		if st := b.State(); st != StateStarted {
			t.Errorf("%v during the look-up", st)
		}
		if stop {
			set.StopService(b)
			if st := waitState(t, b, StateStopped, 10*time.Second); st != StateStopped {
				t.Errorf("%v: the stop waits", st)
			}
			close(answer)
			continue
		}
		close(answer)
		waitUntil(t, "the new daemon", func() bool {
			p := 0
			set.WithGraphLock(func() { p = b.daemonPID })
			return p > 0 && p != pid && b.State() == StateStarted
		})
		set.StopService(b)
		mustState(t, b, StateStopped, 10*time.Second)
	}
}
