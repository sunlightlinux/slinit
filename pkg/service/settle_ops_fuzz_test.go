package service

import (
	"fmt"
	"math/rand"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// TestServicesSettleAfterRandomOps drives a random graph of six services,
// with every kind of link and restart setting, through a random run of
// what an operator asks for (start, stop, forced stop, restart, release,
// pin, unpin) and what processes do (a crash, a start that fails), some of
// it while starts and stops are under way. Then every process that is
// starting comes up, every one told to stop ends and every restart delay
// runs out: no service may be left STARTING or STOPPING, nor up with
// nothing that wants it or without what it requires, first with the pins as
// they are (a pin may hold a stop up), then with none, and a shutdown must
// stop them all. In some runs the shutdown comes at once.
//
// SETTLEFUZZ_ITERS raises the iteration count, SETTLEFUZZ_SEED picks another
// sequence. A failing run is minimised before it is reported.
func TestServicesSettleAfterRandomOps(t *testing.T) {
	iters := 5000
	if testing.Short() {
		iters = 500
	}
	if v, err := strconv.Atoi(os.Getenv("SETTLEFUZZ_ITERS")); err == nil && v > 0 {
		iters = v
	}
	seed := int64(20261224)
	if v, err := strconv.ParseInt(os.Getenv("SETTLEFUZZ_SEED"), 10, 64); err == nil {
		seed = v
	}
	failed := 0
	for i := seed; i < seed+int64(iters); i++ {
		p := genSettleProg(i)
		if p.run() == "" {
			continue
		}
		p = p.minimise()
		t.Errorf("seed %d: %s", i, p.fails())
		if failed++; failed == 10 {
			t.Fatal("no more after ten failures")
		}
	}
}

const settleN = 6

// settleSvc plays a process service: one process for each run, whose start,
// readiness and end the run decides. What it does with them is what
// ProcessService does (BringUp, BringDown, dispatchAfterExitLocked).
type settleSvc struct {
	ServiceRecord
	cfg        settleCfg
	proc       bool // it has a process
	stopIssued bool // which was told to stop
	failNext   bool // the next BringUp fails
	delayed    bool // a restart delay is running
	exit       ExitStatus
}

// settleCfg is how one service of a run behaves.
type settleCfg struct {
	slowUp, slowDown bool
	interrupt        int // a start under way: 0 cannot be interrupted, 1 at once, 2 when its process ends
	restart          AutoRestartMode
	delay, direct    bool
	partOf           int // -1: none
	conflicts        int // the same
}

func (s *settleSvc) GetExitStatus() ExitStatus { return s.exit }

func (s *settleSvc) BringUp() bool {
	if s.proc {
		s.Started() // a stop taken back
		return true
	}
	s.exit = ExitStatus{}
	if s.failNext {
		s.failNext = false
		return false
	}
	s.proc = true
	if !s.cfg.slowUp {
		s.Started()
	}
	return true
}

func (s *settleSvc) BringDown() {
	if !s.proc {
		s.Stopped()
		return
	}
	s.stopIssued = true
	if !s.cfg.slowDown {
		s.end(0)
	}
}

func (s *settleSvc) CanInterruptStart() bool { return s.waitingForDeps || s.cfg.interrupt > 0 }

func (s *settleSvc) InterruptStart() bool {
	if s.waitingForDeps || !s.proc || s.cfg.interrupt == 1 {
		return true
	}
	s.stopIssued = true
	s.state.Store(StateStopping)
	s.dropStartSlot()
	return false
}

func (s *settleSvc) ScheduleRestartWithBackoff() bool {
	s.delayed = s.cfg.delay
	return s.delayed
}

func (s *settleSvc) CancelPendingRestart() bool {
	was := s.delayed
	s.delayed = false
	return was
}

// end is the process ending with code. Caller holds queueMu.
func (s *settleSvc) end(code int) {
	s.proc = false
	s.exit = ExitStatus{HasStatus: true, WaitStatus: syscall.WaitStatus(code << 8)}
	restarts := func() bool {
		return s.desired.Load() == StateStarted && !s.pinnedStopped && !s.restartLimitExhausted
	}
	switch s.state.Load() {
	case StateStarting:
		if s.waitingForDeps {
			s.services.AddTransitionQueue(s)
			return
		}
		s.stopReason = ReasonFailed
		s.failedToStart(false, true)
	case StateStopping:
		if s.waitingForDeps {
			if restarts() {
				s.stopReason = ReasonTerminated
				s.Stopped()
			}
			return
		}
		s.stopIssued = false
		s.Stopped()
	case StateStarted:
		s.stopReason = ReasonTerminated
		s.forceStop = true
		s.doStop(false)
		s.services.processQueuesLocked()
		if s.state.Load() == StateStopping && s.waitingForDeps && restarts() {
			s.Stopped()
		}
	}
}

// step lets what the service waits for happen, and says whether there was
// anything. Caller holds queueMu.
func (s *settleSvc) step() bool {
	switch st := s.state.Load(); {
	case st == StateStarting && s.proc && !s.waitingForDeps:
		s.Started()
	case st == StateStopping && s.proc && s.stopIssued:
		s.end(0)
	case s.delayed:
		// ProcessService.fireDelayedInitiateStartLocked.
		s.delayed = false
		if st != StateStopped {
			break
		}
		if s.desired.Load() != StateStarted || s.pinnedStopped {
			s.abandonPendingRestart()
		} else {
			s.initiateStart()
		}
	default:
		return false
	}
	s.services.processQueuesLocked()
	return true
}

type settleOp struct {
	op, a int
	edge  int // add-dep, rm-dep: which of the run's links
}

type settleEdge struct {
	from, to int
	typ      DependencyType
}

type settleProg struct {
	cfg   [settleN]settleCfg
	edges []settleEdge
	ops   []settleOp
	cut   bool // the shutdown comes at once, amid all this
}

var settleOps = []string{"start", "start", "start", "start --pin", "stop", "stop", "stop --force",
	"restart", "stop+start", "release", "pin", "unpin", "crash", "crash", "end", "fail-next", "rm-dep", "add-dep",
	"step", "step", "step", "step", "step", "step"}

func genSettleProg(seed int64) settleProg {
	rng := rand.New(rand.NewSource(seed))
	var p settleProg
	for i := range p.cfg {
		c := &p.cfg[i]
		c.slowUp, c.slowDown = rng.Intn(2) == 0, rng.Intn(2) == 0
		c.interrupt = rng.Intn(3)
		c.restart = []AutoRestartMode{RestartNever, RestartNever, RestartAlways, RestartOnFailure, RestartOnSuccess}[rng.Intn(5)]
		c.delay = rng.Intn(3) == 0
		c.direct = rng.Intn(4) == 0
		c.partOf, c.conflicts = -1, -1
		if rng.Intn(5) == 0 {
			c.partOf = rng.Intn(settleN)
		}
		if rng.Intn(6) == 0 {
			c.conflicts = rng.Intn(settleN)
		}
	}
	p.cut = rng.Intn(4) == 0
	types := []DependencyType{DepRegular, DepRegular, DepMilestone, DepWaitsFor, DepSoft, DepBefore, DepPreparedBy}
	for range 3 + rng.Intn(6) {
		p.edges = append(p.edges, settleEdge{rng.Intn(settleN), rng.Intn(settleN), types[rng.Intn(len(types))]})
	}
	for range 5 + rng.Intn(30) {
		p.ops = append(p.ops, settleOp{rng.Intn(len(settleOps)), rng.Intn(settleN), rng.Intn(64)})
	}
	return p
}

// fails is run, asked more than once: the order in which services are
// walked is a map's in places.
func (p settleProg) fails() string {
	for range 8 {
		if msg := p.run(); msg != "" {
			return msg
		}
	}
	return ""
}

func (p settleProg) minimise() settleProg {
	try := func(change func(q *settleProg)) bool {
		q := p
		q.edges, q.ops = slices.Clone(p.edges), slices.Clone(p.ops)
		change(&q)
		if q.fails() == "" {
			return false
		}
		p = q
		return true
	}
	for changed := true; changed; {
		changed = false
		for i := len(p.ops) - 1; i >= 0; i-- {
			changed = try(func(q *settleProg) { q.ops = slices.Delete(q.ops, i, i+1) }) || changed
		}
		for i := range p.edges {
			if p.edges[i] != (settleEdge{}) { // the ops go by its index
				changed = try(func(q *settleProg) { q.edges[i] = settleEdge{} }) || changed
			}
		}
		for i := range p.cfg {
			for _, f := range []func(c *settleCfg){
				func(c *settleCfg) { c.slowUp = false },
				func(c *settleCfg) { c.slowDown = false },
				func(c *settleCfg) { c.interrupt = 1 },
				func(c *settleCfg) { c.restart = RestartNever },
				func(c *settleCfg) { c.delay = false },
				func(c *settleCfg) { c.direct = false },
				func(c *settleCfg) { c.partOf = -1 },
			} {
				c := p.cfg[i]
				if f(&c); c != p.cfg[i] {
					changed = try(func(q *settleProg) { q.cfg[i] = c }) || changed
				}
			}
		}
	}
	return p
}

// run returns what is wrong at the end, "" for nothing.
func (p settleProg) run() string {
	set, _ := newTestSet()
	svcs := make([]*settleSvc, settleN)
	var trace []string
	for i := range svcs {
		s := &settleSvc{cfg: p.cfg[i]}
		s.ServiceRecord = *NewServiceRecord(s, set, fmt.Sprintf("s%d", i), TypeProcess)
		s.SetAutoRestart(s.cfg.restart)
		if s.cfg.direct {
			s.SetRestartMode(RestartModeDirect)
		}
		if s.cfg.partOf >= 0 && s.cfg.partOf != i {
			s.SetPartOf([]string{fmt.Sprintf("s%d", s.cfg.partOf)})
		}
		if s.cfg.conflicts >= 0 && s.cfg.conflicts != i {
			s.SetConflicts([]string{fmt.Sprintf("s%d", s.cfg.conflicts)})
		}
		set.AddService(s)
		svcs[i] = s
		if c := (settleCfg{interrupt: 1, partOf: -1, conflicts: -1}); s.cfg != c {
			trace = append(trace, fmt.Sprintf("s%d: %+v", i, s.cfg))
		}
	}
	for _, e := range p.edges {
		if set.AddDependency(svcs[e.from], svcs[e.to], e.typ) == nil {
			trace = append(trace, fmt.Sprintf("s%d %v s%d", e.from, e.typ, e.to))
		}
	}
	states := func() string {
		var b strings.Builder
		for _, s := range svcs {
			fmt.Fprintf(&b, " %v", s.State())
			if s.waitingForDeps {
				b.WriteString("(w)")
			}
			if s.State() != StateStopped && s.desired.Load() == StateStopped {
				b.WriteString("(-)")
			}
		}
		return b.String()
	}
	note := func(what string) { trace = append(trace, fmt.Sprintf("%-16s%s", what, states())) }

	for _, o := range p.ops {
		s := svcs[o.a]
		op := settleOps[o.op]
		did := true
		switch op {
		case "start", "start --pin":
			set.StartServiceUnlessShuttingDown(s, op == "start --pin")
		case "stop":
			if did = !s.IsStartPinned(); did {
				set.StopService(s)
			}
		case "stop --force":
			if did = !s.IsStartPinned(); did { // refused, as a stop is
				set.ForceStopService(s)
			}
		case "restart":
			_, did = set.RestartService(s)
		case "stop+start":
			if did = s.State() != StateStopped && !s.IsStartPinned(); did {
				set.MarkRestartingService(s)
				set.StopService(s)
				set.StartService(s)
			}
		case "release":
			set.ReleaseService(s)
		case "pin":
			if did = s.State() == StateStarted; did {
				set.PinStartService(s)
			}
		case "unpin":
			did = s.pinnedStarted
			set.UnpinService(s)
		case "crash", "end":
			if did = s.proc; did {
				set.WithGraphLock(func() {
					s.end(map[string]int{"crash": 1, "end": 0}[op])
					set.processQueuesLocked()
				})
			}
		case "fail-next":
			s.failNext = true
		case "add-dep", "rm-dep":
			e := p.edges[o.edge%len(p.edges)]
			from, to := svcs[e.from], svcs[e.to]
			if op == "add-dep" {
				did = set.AddDependency(from, to, e.typ) == nil
			} else {
				did = set.RemoveDependency(from, to, e.typ)
			}
			op = fmt.Sprintf("%s %v %d on", op, e.typ, e.to)
			o.a = e.from
		case "step":
			set.WithGraphLock(func() { did = s.step() })
		}
		if did {
			note(fmt.Sprintf("%s s%d", op, o.a))
		}
	}

	// A pin may keep a service up without what it requires.
	everPinned := slices.ContainsFunc(p.ops, func(o settleOp) bool { return strings.HasSuffix(settleOps[o.op], "pin") })

	// settle lets everything happen, and returns what is left under way.
	settle := func(when string, pins bool) string {
		n := 0
		for moved := true; moved; {
			moved = false
			for i, s := range svcs {
				var did bool
				set.WithGraphLock(func() { did = s.step() })
				if did {
					note(fmt.Sprintf("(step s%d)", i))
					moved = true
				}
			}
			if n++; n > 1000 {
				return when + ": it never ends"
			}
		}
		if pins && slices.ContainsFunc(svcs, func(s *settleSvc) bool { return s.pinnedStarted }) {
			return ""
		}
		for i, s := range svcs {
			if st := s.State(); st == StateStarting || st == StateStopping {
				return fmt.Sprintf("%s: s%d stuck in %v", when, i, st)
			}
			if s.State() == StateStarted {
				n := 0
				if s.startExplicit {
					n++
				}
				for _, d := range s.dependents {
					if d.HoldingAcq {
						n++
					}
				}
				if n != s.requiredBy || n == 0 || s.desired.Load() != StateStarted {
					return fmt.Sprintf("%s: s%d is up, wanted by %d, count %d, target %v", when, i, n, s.requiredBy, s.desired.Load())
				}
				for _, d := range s.dependsOn {
					if !everPinned && d.IsHard() && d.DepType != DepMilestone && (!d.HoldingAcq || d.To.State() != StateStarted) {
						return fmt.Sprintf("%s: s%d is up without %s", when, i, d.To.Name())
					}
				}
			}
		}
		return ""
	}
	msg := ""
	if !p.cut {
		msg = settle("settled", true)
	}
	if msg == "" && !p.cut {
		for i, s := range svcs {
			if s.pinnedStarted {
				set.UnpinService(s)
				note(fmt.Sprintf("unpin s%d", i))
			}
		}
		msg = settle("unpinned", false)
	}
	if msg == "" {
		set.StopAllServices(ShutdownPoweroff)
		note("SHUTDOWN")
		msg = settle("shutdown", false)
		if n := set.CountActiveServices(); msg == "" && (n != 0 || slices.ContainsFunc(svcs, func(s *settleSvc) bool { return s.State() != StateStopped })) {
			msg = fmt.Sprintf("shutdown: %d still active", n)
		}
	}
	if msg == "" {
		return ""
	}
	return msg + "\n  " + strings.Join(trace, "\n  ")
}
