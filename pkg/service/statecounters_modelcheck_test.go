package service

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Model check of the record's bookkeeping: random operations (shaped as
// pkg/control issues them) on a small random DAG of held-transition test
// services, with the two counters checked after every step and the whole
// set required to come to rest after StopAllServices. Failures are shrunk.
//
// Each seed runs twice: once straight to the shutdown, and once for
// liveness, which first completes every held transition and then
// requires that nothing waits for an event already gone (lostEvent) and,
// once every pin is taken away, that nothing is left STARTING or
// STOPPING — before the shutdown, which would otherwise hide a wedge.
//
//	MC_START=N        first seed (20000 seeds run)
//	MC_SEED=N         replay one seed (TestModelCheckOneSeed), MC_VERBOSE=1
//	MC_LIVENESS=0     the shutdown pass only
//	MC_NOPIN=1        no --pin on start/stop
//	MC_ORDER=1        also fail a BringUp made while a dependency the
//	                  service is ordered after is STARTING toward STARTED;
//	                  seeds 4005, 10826, 14083, 14921, 18457 of the default
//	                  run did until a stop put off by a start that cannot
//	                  be interrupted kept the ordering waits (record.go
//	                  startGoesOn); clean since over 1-300000 both modes
//
//
//	requiredBy == startExplicit + #dependents holding an acquisition
//	activeServices == #records with countedActive

type mcSvc struct {
	testSvc
	denyRestart bool
}

func (s *mcSvc) CheckRestart() bool { return !s.denyRestart }

// mcOrderViolation records the first BringUp made while a dependency
// the service is ordered after (before/after) is STARTING toward
// STARTED: the ordering probe (MC_ORDER=1).
var mcOrderViolation string

func (s *mcSvc) BringUp() bool {
	if mcOrderViolation == "" {
		for _, d := range s.Record().dependsOn {
			dr := d.To.Record()
			if d.IsOnlyOrdering() && dr.State() == StateStarting && dr.TargetState() == StateStarted {
				mcOrderViolation = fmt.Sprintf("%s brought up while %s, which it is ordered after (%v), is STARTING", s.Name(), d.To.Name(), d.DepType)
			}
		}
	}
	return s.testSvc.BringUp()
}

func newMCSvc(t *testing.T, set *ServiceSet, name string) *mcSvc {
	s := &mcSvc{}
	s.testSvc = testSvc{t: t, autoStart: true, autoStop: true}
	s.ServiceRecord = *NewServiceRecord(s, set, name, TypeInternal)
	return s
}

type mcRig struct {
	t     *testing.T
	set   *ServiceSet
	svcs  []*mcSvc
	log   []string
	quiet bool
}

var mcDepTypes = []DependencyType{DepRegular, DepSoft, DepWaitsFor, DepMilestone, DepBefore, DepAfter}

func newMCRig(t *testing.T, r *rand.Rand, n int) *mcRig {
	set, _ := newTestSet()
	m := &mcRig{t: t, set: set}
	for i := 0; i < n; i++ {
		s := newMCSvc(t, set, fmt.Sprintf("s%d", i))
		s.autoStart = r.Intn(2) == 0
		s.autoStop = r.Intn(2) == 0
		s.delayRestart = r.Intn(3) == 0
		if r.Intn(2) == 0 {
			s.Record().autoRestart = RestartAlways
		}
		set.AddService(s)
		m.svcs = append(m.svcs, s)
		m.log = append(m.log, fmt.Sprintf("cfg s%d autoStart=%v autoStop=%v delay=%v restart=%v", i, s.autoStart, s.autoStop, s.delayRestart, s.Record().autoRestart))
	}
	for i := 1; i < n; i++ {
		for j := 0; j < i; j++ {
			k := r.Intn(len(mcDepTypes) + 3)
			if k < len(mcDepTypes) {
				m.svcs[i].Record().AddDep(m.svcs[j], mcDepTypes[k])
				m.log = append(m.log, fmt.Sprintf("dep s%d -> s%d %v", i, j, mcDepTypes[k]))
			}
		}
	}
	return m
}

func (m *mcRig) check(when string) string {
	if mcOrder && mcOrderViolation != "" {
		return when + ": " + mcOrderViolation
	}
	active := 0
	for _, s := range m.svcs {
		rec := s.Record()
		if rec.countedActive {
			active++
		}
		want := 0
		if rec.startExplicit {
			want++
		}
		for _, d := range rec.dependents {
			if d.HoldingAcq {
				want++
			}
		}
		if rec.requiredBy != want {
			return fmt.Sprintf("%s: %s requiredBy=%d, want %d (explicit=%v)", when, s.Name(), rec.requiredBy, want, rec.startExplicit)
		}
		if rec.requiredBy < 0 {
			return fmt.Sprintf("%s: %s requiredBy=%d", when, s.Name(), rec.requiredBy)
		}
	}
	if active != m.set.activeServices {
		return fmt.Sprintf("%s: activeServices=%d, countedActive records=%d", when, m.set.activeServices, active)
	}
	return ""
}

// lostEvent reports a service in STARTING or STOPPING that nothing will
// move on, pins or not, once every held transition has completed: the
// event it waits for has already come and gone. A start waiting for its
// dependencies must wait for one that is not STARTED (dependencyStarted
// would have queued it), a stop waiting for its dependents for a hard
// one not yet stopped (dependentStopped), and one not waiting must have
// asked its process to move (BringUp, BringDown), whose completion the
// quiesce delivers.
func (m *mcRig) lostEvent(when string) string {
	for _, s := range m.svcs {
		rec := s.Record()
		switch rec.State() {
		case StateStarting:
			if !rec.waitingForDeps {
				if !s.upReqd {
					return fmt.Sprintf("%s: %s STARTING, not waiting for dependencies, never brought up", when, s.Name())
				}
				continue
			}
			if rec.IsStartPinned() && rec.TargetState() == StateStopped {
				// To stop once up, a pin keeping it: held by the pin
				// (seed 452434: dept-pinned, its milestone dependency
				// stopped for good under it; analysed in
				// TestScenarioDeptPinnedStartingWithMilestoneStoppedForGood).
				continue
			}
			waits := false
			for _, d := range rec.dependsOn {
				dr := d.To.Record()
				// STOPPED for good, and not held so by a pin or a
				// restart-delay: nothing will start it.
				gone := dr.State() == StateStopped && dr.TargetState() == StateStopped &&
					!dr.pinnedStopped && !dr.restartPending
				if d.WaitingOn && dr.State() != StateStarted && !gone {
					waits = true
				}
			}
			if !waits {
				return fmt.Sprintf("%s: %s STARTING, waiting for no dependency that is not STARTED or stopped for good", when, s.Name())
			}
		case StateStopping:
			if !rec.waitingForDeps {
				if !s.downReqd {
					return fmt.Sprintf("%s: %s STOPPING, not waiting for dependents, never brought down", when, s.Name())
				}
				continue
			}
			if rec.stopCheckDependents() {
				return fmt.Sprintf("%s: %s STOPPING, waiting for dependents that have all stopped", when, s.Name())
			}
		}
	}
	return ""
}

var mcVerbose = os.Getenv("MC_VERBOSE") != ""
var mcFinal bool

func (m *mcRig) dump() string {
	var b strings.Builder
	for _, l := range m.log {
		b.WriteString("  " + l + "\n")
	}
	b.WriteString(m.dumpState())
	return b.String()
}

func (m *mcRig) dumpState() string {
	var b strings.Builder
	for _, s := range m.svcs {
		rec := s.Record()
		fmt.Fprintf(&b, "  %s [aStart=%v aStop=%v delay=%v restart=%v] state=%v desired=%v reqBy=%d explicit=%v counted=%v pend=%v wfd=%v pinS=%v dpin=%v pinT=%v\n",
			s.Name(), s.autoStart, s.autoStop, s.delayRestart, rec.autoRestart, rec.State(), rec.TargetState(), rec.requiredBy, rec.startExplicit, rec.countedActive,
			rec.restartPending, rec.waitingForDeps, rec.pinnedStarted, rec.deptPinnedStarted, rec.pinnedStopped)
		for _, d := range rec.dependsOn {
			fmt.Fprintf(&b, "     -> %s %v hold=%v wait=%v\n", d.To.Name(), d.DepType, d.HoldingAcq, d.WaitingOn)
		}
	}
	return b.String()
}

// step performs one random operation under queueMu, then drains.
type mcOp struct{ i, op, sub int }

func randOp(r *rand.Rand, n int) mcOp {
	return mcOp{r.Intn(n), r.Intn(18), r.Intn(5)}
}

func (m *mcRig) step(r *rand.Rand) {
	m.do(randOp(r, len(m.svcs)))
}

func (m *mcRig) do(o mcOp) {
	set := m.set
	i := o.i
	s := m.svcs[i]
	rec := s.Record()
	op := o.op
	var name string
	set.queueMu.Lock()
	switch op {
	case 0, 1:
		// slinitctl start [--pin] (handleStartService)
		pin := o.sub&1 != 0 && !mcNoPin
		name = "start"
		if pin {
			name = "start--pin"
		}
		if rec.IsStopPinned() && rec.State() != StateStarted {
			name += "(refused)"
			break
		}
		s.Start()
		set.processQueuesLocked()
		if pin {
			s.PinStart()
		}
	case 2:
		// slinitctl stop [--pin] [--force] (handleStopService)
		pin := o.sub&1 != 0 && !mcNoPin
		force := o.sub&2 != 0
		name = fmt.Sprintf("stop(pin=%v,force=%v)", pin, force)
		if rec.State() == StateStopped {
			s.Stop(true)
			set.propagateStop(s)
			set.processQueuesLocked()
			if pin {
				s.PinStop()
			}
			break
		}
		if rec.IsStartPinned() {
			name += "(refused)"
			break
		}
		s.Stop(true)
		if force {
			rec.ForcedStop()
		}
		set.propagateStop(s)
		set.processQueuesLocked()
		if pin {
			s.PinStop()
		}
	case 3:
		name = "release"
		s.Stop(false)
	case 4:
		// slinitctl restart, single request (restart flag)
		name = "restart"
		if rec.State() == StateStopped || rec.IsStartPinned() {
			name += "(refused)"
			break
		}
		rec.MarkRestarting()
		s.Stop(true)
		set.propagateStop(s)
		set.processQueuesLocked()
		if !rec.IsStopPinned() || rec.State() == StateStarted {
			s.Start()
		}
	case 5:
		name = "dinit-restart"
		rec.Restart()
	case 6, 7:
		name = "unpin"
		s.Unpin()
	case 8, 9:
		name = "wake"
		if rec.State() == StateStarted || rec.IsStopPinned() {
			name += "(refused)"
			break
		}
		rec.Wake()
	case 10, 11:
		name = "complete-start"
		if rec.State() == StateStarting && s.upReqd {
			s.Started()
			s.upReqd = false
		}
	case 12, 13:
		name = "complete-stop"
		if rec.State() == StateStopping && s.downReqd {
			s.Stopped()
		}
	case 14:
		name = "fail-start"
		if rec.State() == StateStarting && s.upReqd {
			s.upReqd = false
			s.downReqd = true
			rec.stopReason = ReasonFailed
			rec.state.Store(StateStopping)
			rec.failedToStart(false, true)
			s.downReqd = false
		}
	case 15:
		name = "toggle"
		switch o.sub {
		case 0:
			s.autoStart = !s.autoStart
		case 1:
			s.autoStop = !s.autoStop
		case 2:
			s.delayRestart = !s.delayRestart
		case 3:
			if rec.autoRestart == RestartNever {
				rec.autoRestart = RestartAlways
			} else {
				rec.autoRestart = RestartNever
			}
		case 4:
			s.denyRestart = !s.denyRestart
		}
	case 16:
		name = "crash/fire"
		if s.restartArmed {
			name = "fire-restart-delay"
			set.queueMu.Unlock()
			s.fireRestartDelay()
			set.queueMu.Lock()
		} else if rec.State() == StateStarted {
			// ProcessService.handleTerminationLocked: the process is gone,
			// so BringDown finds no pid and stops at once.
			name = "crash"
			saved := s.autoStop
			s.autoStop = true
			set.ClearOperatorStop()
			rec.stopReason = ReasonTerminated
			rec.forceStop = true
			rec.doStop(false)
			set.processQueuesLocked()
			if rec.State() == StateStopping && rec.waitingForDeps &&
				rec.TargetState() == StateStarted && !rec.pinnedStopped && !rec.restartLimitExhausted {
				rec.Stopped()
				set.processQueuesLocked()
			}
			s.autoStop = saved
		}
	case 17:
		// dispatchAfterExitLocked, STOPPING while waiting for dependents:
		// the process exited.
		name = "exit-while-stopping"
		if rec.State() == StateStopping && rec.waitingForDeps && s.downCount == 0 {
			if rec.TargetState() == StateStarted && !rec.pinnedStopped && !rec.restartLimitExhausted {
				rec.stopReason = ReasonTerminated
				rec.Stopped()
			}
		}
	}
	set.processQueuesLocked()
	set.queueMu.Unlock()
	if name == "toggle" {
		name = []string{"toggle-autostart", "toggle-autostop", "toggle-delayrestart", "toggle-restart", "toggle-denyrestart"}[o.sub]
	}
	m.log = append(m.log, fmt.Sprintf("%s s%d", name, i))
}

// settle brings everything down the way a shutdown does, completing every
// held transition, and reports anything left active.
func (m *mcRig) quiesce() {
	set := m.set
	for _, s := range m.svcs {
		s.autoStart, s.autoStop = true, true
	}
	for round := 0; round < 50; round++ {
		set.queueMu.Lock()
		for _, s := range m.svcs {
			rec := s.Record()
			if rec.State() == StateStarting && s.upReqd {
				s.Started()
				s.upReqd = false
			}
			if rec.State() == StateStopping && s.downReqd {
				s.Stopped()
			}
		}
		set.processQueuesLocked()
		set.queueMu.Unlock()
		for _, s := range m.svcs {
			s.fireRestartDelay()
		}
	}
}

// mcLiveness selects the pass settle makes (see the header); the tests
// set it, for each seed, after mcPasses.
var mcLiveness bool

func mcPasses() []bool {
	if os.Getenv("MC_LIVENESS") == "0" {
		return []bool{false}
	}
	return []bool{false, true}
}

var mcNoPin = os.Getenv("MC_NOPIN") != ""
var mcOrder = os.Getenv("MC_ORDER") != ""

func (m *mcRig) settle() string {
	set := m.set
	m.quiesce()
	if mcLiveness {
		if msg := m.check("after quiesce"); msg != "" {
			return msg
		}
		if msg := m.lostEvent("after quiesce"); msg != "" {
			return msg
		}
		// A pin may hold a service in STARTING or STOPPING for as long
		// as it is up (a dependency stopping waits for a dependent
		// pinned started), so the pins go first, as `slinitctl unpin`
		// takes them away (UnpinService), and then nothing may be left
		// in between.
		set.queueMu.Lock()
		for _, s := range m.svcs {
			s.Unpin()
			set.processQueuesLocked()
		}
		set.queueMu.Unlock()
		m.quiesce()
		if msg := m.check("after unpin"); msg != "" {
			return msg
		}
		for _, s := range m.svcs {
			if st := s.State(); st == StateStarting || st == StateStopping {
				return fmt.Sprintf("after quiesce and unpin (no shutdown): %s wedged in %v", s.Name(), st)
			}
		}
	}
	set.StopAllServices(ShutdownPoweroff)
	for round := 0; round < 50; round++ {
		set.queueMu.Lock()
		for _, s := range m.svcs {
			rec := s.Record()
			if rec.State() == StateStarting && s.upReqd {
				s.Started()
				s.upReqd = false
			}
			if rec.State() == StateStopping && s.downReqd {
				s.Stopped()
			}
		}
		set.processQueuesLocked()
		set.queueMu.Unlock()
		for _, s := range m.svcs {
			s.fireRestartDelay()
		}
	}
	if msg := m.check("after settle"); msg != "" {
		return msg
	}
	for _, s := range m.svcs {
		if s.State() != StateStopped {
			return fmt.Sprintf("after shutdown: %s is %v", s.Name(), s.State())
		}
	}
	if set.activeServices != 0 {
		return fmt.Sprintf("after shutdown: activeServices=%d", set.activeServices)
	}
	return ""
}

func runModelCheck(t *testing.T, seed int64, nOps int) (string, *mcRig) {
	r := rand.New(rand.NewSource(seed))
	n := 2 + r.Intn(3)
	graphSeed := r.Int63()
	ops := make([]mcOp, nOps)
	for k := range ops {
		ops[k] = randOp(r, n)
	}
	msg, m := replayMC(t, n, graphSeed, ops)
	if msg == "" {
		return "", m
	}
	// shrink
	for changed := true; changed; {
		changed = false
		for k := 0; k < len(ops); k++ {
			try := append(append([]mcOp{}, ops[:k]...), ops[k+1:]...)
			if msg2, _ := replayMC(nil, n, graphSeed, try); msg2 != "" {
				ops = try
				changed = true
				k--
			}
		}
	}
	mcFinal = true
	defer func() { mcFinal = false }()
	return replayMC(t, n, graphSeed, ops)
}

func replayMC(t *testing.T, n int, graphSeed int64, ops []mcOp) (string, *mcRig) {
	if t == nil {
		t = &testing.T{}
	}
	r := rand.New(rand.NewSource(graphSeed))
	mcOrderViolation = ""
	m := newMCRig(t, r, n)
	if msg := m.check("initial"); msg != "" {
		return msg, m
	}
	for _, o := range ops {
		m.do(o)
		if mcVerbose && mcFinal {
			fmt.Printf("=== %s active=%d\n%s", m.log[len(m.log)-1], m.set.activeServices, m.dumpState())
		}
		if msg := m.check("after " + m.log[len(m.log)-1]); msg != "" {
			return msg, m
		}
	}
	return m.settle(), m
}

func TestModelCheckOneSeed(t *testing.T) {
	seed, err := strconv.ParseInt(os.Getenv("MC_SEED"), 10, 64)
	if err != nil {
		t.Skip("MC_SEED not set")
	}
	defer func() { mcLiveness = false }()
	for _, live := range mcPasses() {
		mcLiveness = live
		msg, m := runModelCheck(t, seed, 40)
		t.Logf("liveness=%v result: %q\n%s", live, msg, m.dump())
	}
}

func TestModelCheckRecordCounters(t *testing.T) {
	defer func() { mcLiveness = false }()
	fails := 0
	for seed := mcStartSeed(); seed <= mcStartSeed()+20000 && fails < 3; seed++ {
		for _, live := range mcPasses() {
			mcLiveness = live
			msg, m := runModelCheck(t, seed, 40)
			if msg != "" {
				fails++
				t.Errorf("seed %d (liveness=%v): %s\n%s", seed, live, msg, m.dump())
				break
			}
		}
	}
}

func TestModelCheckCoverage(t *testing.T) {
	hist := map[string]int{}
	for seed := int64(1); seed <= 2000; seed++ {
		r := rand.New(rand.NewSource(seed))
		m := newMCRig(t, r, 2+r.Intn(3))
		for k := 0; k < 30; k++ {
			m.step(r)
			for _, s := range m.svcs {
				hist[s.State().String()]++
				if s.Record().restartPending {
					hist["pending"]++
				}
				if s.Record().pinnedStarted {
					hist["pinS"]++
				}
			}
		}
	}
	t.Logf("%v", hist)
}

func mcStartSeed() int64 {
	if v, err := strconv.ParseInt(os.Getenv("MC_START"), 10, 64); err == nil {
		return v
	}
	return 1
}
