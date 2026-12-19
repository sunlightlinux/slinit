package main

import (
	"fmt"
	"os"
	"sync"
	"time"
)

// The handshake for a scheduled shutdown.
//
// ScheduleShutdown hands the time to PID 1, whose timer shuts the machine
// down; PID 1 has no D-Bus, so on its own nobody would emit
// PrepareForShutdown or wait for delay locks, as systemd-logind's
// scheduled handler does. This daemon keeps a timer of its own and runs
// the announcement InhibitDelayMaxSec (and a second) before the time, so
// desktops are warned and delay-lock holders (slinit-inhibit --signal
// included) get their time before PID 1's timer goes off at the time it
// was given — the time reported and walled stays the one asked for. A
// cancel withdraws the warning; so does a backstop if the machine is
// still up well after the time (PID 1 refused, or the schedule was
// cancelled behind this daemon's back).

// schedPrep is the scheduled-shutdown timer's state, under its mutex.
type schedPrep struct {
	mu       sync.Mutex
	timer    *time.Timer
	backstop *time.Timer
	gen      uint64 // bumped by every arm and cancel; a stale firing sees it
	prepared bool   // this timer announced the shutdown
	verb     string // the shutdown last scheduled, and when it is due
	at       time.Time
}

// scheduledBackstop is how long after the scheduled time an announced
// shutdown that did not happen is withdrawn. A variable for the tests.
var scheduledBackstop = 30 * time.Second

// armScheduledPrepare sets the handshake for verb at at, replacing any
// set before (a new schedule replaces the old one in PID 1 as well).
func (m *manager) armScheduledPrepare(verb string, at time.Time) {
	m.cancelScheduledPrepare()
	lead := m.buttonCfg().InhibitDelayMax + time.Second
	m.sched.mu.Lock()
	defer m.sched.mu.Unlock()
	m.sched.gen++
	gen := m.sched.gen
	m.sched.verb, m.sched.at = verb, at
	d := max(time.Until(at.Add(-lead)), 0)
	query, backstop := queryScheduledFn, scheduledBackstop // read here, not in the timer's goroutine
	m.sched.timer = time.AfterFunc(d, func() { m.runScheduledPrepare(gen, verb, at, query, backstop) })
}

func (m *manager) runScheduledPrepare(gen uint64, verb string, at time.Time, query func() (ScheduledShutdown, bool), backstop time.Duration) {
	kind, ok := shutdownKind[verb]
	if !ok {
		return
	}
	// Still this schedule, and still in PID 1? slinitctl shutdown -c may
	// have cancelled it, or shutdown -r +60 moved it, without this daemon
	// hearing; PID 1 reports the time to the second.
	if sched, ok := query(); !ok || sched.Type != verb || !sameSecond(sched.USec, at) {
		return
	}
	m.sched.mu.Lock()
	if m.sched.gen != gen {
		m.sched.mu.Unlock()
		return
	}
	m.mu.Lock()
	busy := m.preparingForShutdown || m.sleeping
	sleeping := m.sleeping
	if !busy {
		m.preparingForShutdown = true
		m.shutdownType = kind
	}
	m.mu.Unlock()
	if busy {
		// A sleep under way: try again once it is over (it ends with
		// the resume), so the shutdown is still announced; bounded by
		// the backstop past the time. Another shutdown in progress owns
		// the preparation, and a failed one re-arms this schedule.
		if sleeping && time.Now().Before(at.Add(backstop)) {
			m.sched.timer = time.AfterFunc(time.Second, func() { m.runScheduledPrepare(gen, verb, at, query, backstop) })
		}
		m.sched.mu.Unlock()
		return
	}
	m.sched.prepared = true
	m.sched.backstop = time.AfterFunc(max(time.Until(at), 0)+backstop, func() {
		m.sched.mu.Lock()
		stale := m.sched.gen != gen || !m.sched.prepared
		m.sched.mu.Unlock()
		if !stale {
			fmt.Fprintf(os.Stderr, "slinit-logind: the scheduled %s did not happen; withdrawing PrepareForShutdown\n", verb)
			m.cancelScheduledPrepare()
		}
	})
	// Signalled under sched.mu, as the withdrawal is: a cancel landing
	// between them must not send its false before this true.
	m.announceShutdown(true, kind)
	m.sched.mu.Unlock()

	delayMax := m.buttonCfg().InhibitDelayMax
	if m.inhibitors != nil && m.inhibitors.waitForDelays("shutdown", delayMax) {
		fmt.Fprintf(os.Stderr, "slinit-logind: delay inhibitors on shutdown still held after %s before the scheduled %s\n",
			delayMax, verb)
	}
	// PID 1's own timer does the shutdown, at the time it was given.
}

// cancelScheduledPrepare stops the timer and withdraws a warning it gave.
func (m *manager) cancelScheduledPrepare() {
	m.sched.mu.Lock()
	m.sched.gen++
	if m.sched.timer != nil {
		m.sched.timer.Stop()
		m.sched.timer = nil
	}
	if m.sched.backstop != nil {
		m.sched.backstop.Stop()
		m.sched.backstop = nil
	}
	withdraw := m.sched.prepared
	m.sched.prepared = false
	defer m.sched.mu.Unlock()
	if !withdraw {
		return
	}
	m.mu.Lock()
	m.preparingForShutdown = false
	m.shutdownType = ""
	m.mu.Unlock()
	m.announceShutdown(false, "")
}

// claimShutdown marks an immediate shutdown of kind as in progress,
// unless a sleep or another shutdown is. A scheduled shutdown's warning
// is not another shutdown: the immediate one supersedes the schedule and
// takes the warning over (tookSchedule), its timers stopped, without a
// signal of its own — the immediate shutdown announces itself. One step
// under both locks, so a sleep cannot slip in between.
func (m *manager) claimShutdown(kind string) (busy, tookSchedule bool) {
	m.sched.mu.Lock()
	defer m.sched.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sleeping || (m.preparingForShutdown && !m.sched.prepared) {
		return true, false
	}
	if m.sched.prepared {
		m.sched.gen++
		for _, t := range []*time.Timer{m.sched.timer, m.sched.backstop} {
			if t != nil {
				t.Stop()
			}
		}
		m.sched.timer, m.sched.backstop = nil, nil
		m.sched.prepared = false
		tookSchedule = true
	}
	m.preparingForShutdown = true
	m.shutdownType = kind
	return false, tookSchedule
}

// rearmScheduledFromPID1 sets the handshake again for what PID 1 has
// scheduled, after an immediate shutdown that took its warning failed.
func (m *manager) rearmScheduledFromPID1() {
	if sched, ok := queryScheduledFn(); ok {
		m.armScheduledPrepare(sched.Type, time.UnixMicro(int64(sched.USec)))
	}
}

// sameSecond reports PID 1's scheduled time (microseconds, computed
// from whole seconds remaining) naming at.
func sameSecond(usec uint64, at time.Time) bool {
	d := time.UnixMicro(int64(usec)).Sub(at)
	return d > -2*time.Second && d < 2*time.Second
}

// queryScheduledFn is queryScheduled, replaceable in tests.
var queryScheduledFn = queryScheduled
