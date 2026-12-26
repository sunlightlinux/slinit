package service

import (
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// MonoStarter starts services at monotonic times, a .timer's
// OnBootSec=, OnUnitActiveSec=, OnActiveSec= and OnUnitInactiveSec=:
//
//   - start-on-boot-sec: once, that long after the kernel booted (at
//     once if that is past when the service loads, as a timer started
//     late elapses at once). It may name several times, as
//     start-on-active-sec below may: once at each;
//   - start-on-unit-active-sec: that long after the service last
//     started, again and again. The last start is the later of the
//     service's own (an operator's counts: a start re-arms the timer)
//     and the last one this timer made, so a run the timer started,
//     still coming up, does not make it fire again at once;
//   - start-on-active-sec: once, that long after the timer was armed
//     (the service loaded; a reload does not arm it again), as a
//     timer's OnActiveSec= counts from its own activation;
//   - start-on-unit-inactive-sec: that long after the service last
//     stopped, again and again, with the last start of this timer
//     counted as well. A scripted job stays STARTED once its command
//     has run, which is it going inactive: its start is what is counted
//     from. A service that has not stopped yet, or is running, is
//     waited for.
//
// A start is timerFire's: a stopped service is started, a finished
// scripted job run again. start-on-calendar-randomized-delay applies
// on top, as RandomizedDelaySec= does to every elapse.
//
// Its state belongs to one goroutine, which runs what Add, Remove, a
// start of a service and a timer queue, in order. Add and Remove may be
// called with queueMu held (a load from inside the state machine, as
// chain-to's), and the goroutine takes queueMu to read a service; with
// no lock of its own there is no order to get wrong.
type MonoStarter struct {
	set    *ServiceSet
	logger ServiceLogger

	qmu  sync.Mutex
	q    []func()
	wake chan struct{}
	done chan struct{}

	// The goroutine's own.
	timers   map[string]*time.Timer
	bootDone map[string]time.Duration // the last start-on-boot-sec that has fired
	lastFire map[string]time.Time     // the last start this timer made
	heard    map[Service]bool         // services listened to for their starts
	now      func() time.Time
	bootTime time.Time
	fires    int // elapses acted on, for tests

	// armedAt is when start-on-active-sec was first armed for the
	// service, and activeDone the last that has fired: both outlive a reload,
	// as bootDone does.
	armedAt    map[string]time.Time
	activeDone map[string]time.Duration
}

// NewMonoStarter returns a running starter for the services of ss.
func NewMonoStarter(ss *ServiceSet, logger ServiceLogger) *MonoStarter {
	m := &MonoStarter{set: ss, logger: logger, wake: make(chan struct{}, 1), done: make(chan struct{}),
		timers: map[string]*time.Timer{}, bootDone: map[string]time.Duration{},
		armedAt: map[string]time.Time{}, activeDone: map[string]time.Duration{}, lastFire: map[string]time.Time{},
		heard: map[Service]bool{}, now: time.Now, bootTime: kernelBootTime()}
	crashguard.Go("service.NewMonoStarter/run", m.run)
	return m
}

// KernelBootTime is kernelBootTime, for slinitctl list-timers.
func KernelBootTime() time.Time { return kernelBootTime() }

// kernelBootTime is when the kernel booted: now less CLOCK_MONOTONIC,
// which like systemd's monotonic timers (and Go's own waits) pauses
// while the machine is suspended.
func kernelBootTime() time.Time {
	var ts unix.Timespec
	if err := unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts); err != nil {
		return time.Now()
	}
	return time.Now().Add(-time.Duration(ts.Nano()))
}

// CountFromStart makes start-on-boot-sec count from now, the manager's
// start, instead of the kernel's boot: in a container, whose kernel
// booted long before it, and for a user instance, as systemd maps
// OnBootSec= onto OnStartupSec= there. Called before any Add.
func (m *MonoStarter) CountFromStart() {
	m.do(func() { m.bootTime = m.now() })
}

// Replace moves the start listener from a record a reload replaced
// (a type change) to the new one, and re-arms.
func (m *MonoStarter) Replace(oldSvc, newSvc Service) {
	m.do(func() {
		if m.heard[oldSvc] {
			oldSvc.Record().RemoveListener(m)
			delete(m.heard, oldSvc)
		}
		m.addLocked(newSvc)
	})
}

func (m *MonoStarter) do(f func()) {
	m.qmu.Lock()
	m.q = append(m.q, f)
	m.qmu.Unlock()
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

func (m *MonoStarter) run() {
	for {
		select {
		case <-m.done:
			for _, t := range m.timers {
				t.Stop()
			}
			return
		case <-m.wake:
		}
		for {
			m.qmu.Lock()
			if len(m.q) == 0 {
				m.qmu.Unlock()
				break
			}
			f := m.q[0]
			m.q = m.q[1:]
			m.qmu.Unlock()
			f()
		}
	}
}

// Add arms svc's monotonic timers, replacing earlier ones; a service
// with none only has an earlier timer removed.
func (m *MonoStarter) Add(svc Service) {
	m.do(func() {
		m.addLocked(svc)
	})
}

// addLocked is Add's work, on the goroutine: listen for the service's
// starts and stops if a timer counts from them, note when
// start-on-active-sec was first armed, and arm.
func (m *MonoStarter) addLocked(svc Service) {
	c := m.conf(svc)
	if (c.active > 0 || c.inactive > 0) && !m.heard[svc] {
		m.heard[svc] = true
		svc.Record().AddListener(m)
	}
	if name := svc.Name(); c.onActive > 0 && m.armedAt[name].IsZero() {
		m.armedAt[name] = m.now()
	}
	m.arm(svc.Name())
}

// Remove disarms name's timer (unloaded).
func (m *MonoStarter) Remove(name string) {
	m.do(func() {
		if t := m.timers[name]; t != nil {
			t.Stop()
			delete(m.timers, name)
			m.note(name, time.Time{})
		}
		// bootDone and lastFire stay: a reload goes through Remove and
		// Add, and a start-on-boot-sec that has fired does not fire
		// again for it (systemd disables a past OnBootSec= on reload).
		for svc := range m.heard {
			if svc.Name() == name {
				svc.Record().RemoveListener(m)
				delete(m.heard, svc)
			}
		}
	})
}

// Forget drops what outlives a reload (Remove keeps it) once the
// service is really unloaded, so that the same name loaded again
// counts start-on-active-sec from its own load.
func (m *MonoStarter) Forget(name string) {
	m.do(func() {
		delete(m.armedAt, name)
		delete(m.activeDone, name)
		delete(m.lastFire, name)
	})
}

// ServiceEvent re-arms on a start, which moves
// start-on-unit-active-sec on, and on a stop, after which a service
// that ran is due again.
func (m *MonoStarter) ServiceEvent(svc Service, event ServiceEvent) {
	if event == EventStarted || event == EventStopped {
		m.do(func() {
			if m.heard[svc] {
				m.arm(svc.Name())
			}
		})
	}
}

// Close disarms every timer and stops the goroutine.
func (m *MonoStarter) Close() { close(m.done) }

type monoConf struct {
	boot, active, delay time.Duration
	onActive, inactive  time.Duration // start-on-active-sec, start-on-unit-inactive-sec
	bootMore            []time.Duration
	onActiveMore        []time.Duration
	fixed               bool // start-on-calendar-fixed-random-delay
	started             time.Time
	// inactiveSince is when the service went inactive, zero if it has
	// not or is not now: it is STOPPED (its last stop), or a scripted job
	// whose command has finished (the later of that, which is when it
	// reached STARTED, and the last stop). slinit's timers all treat a
	// finished scripted job as systemd treats an inactive oneshot, and
	// run it again.
	inactiveSince time.Time
	// running: started and not a scripted job, which a timer cannot
	// start again; its start-on-unit-active-sec waits for the stop, as
	// systemd's timer waits while the unit it started is active.
	running bool
}

func (m *MonoStarter) conf(svc Service) monoConf {
	m.set.queueMu.Lock()
	defer m.set.queueMu.Unlock()
	r := svc.Record()
	_, scripted := svc.(*ScriptedService)
	running := r.state.Load() == StateStarted && !scripted
	var inactiveSince time.Time
	switch st := r.state.Load(); {
	case st == StateStopped:
		inactiveSince = r.stoppedTime
	case st == StateStarted && scripted:
		inactiveSince = r.stoppedTime
		if r.startedTime.After(inactiveSince) {
			inactiveSince = r.startedTime
		}
	}
	return monoConf{bootMore: r.startOnBootMore, onActiveMore: r.startOnActiveMore, boot: r.startOnBootSec, active: r.startOnUnitActiveSec, delay: r.startOnCalendarDelay,
		onActive: r.startOnActiveSec, inactive: r.startOnUnitInactiveSec, fixed: r.startOnCalendarFixedDelay,
		started: r.startedTime, running: running, inactiveSince: inactiveSince}
}

// onceNext is the next of the times first and more, in order, a timer that
// fires once at each has to fire at; done is the last it has fired at. 0
// for none: a single one is over once it has fired, whatever a reload has
// made of it since.
func onceNext(first time.Duration, more []time.Duration, done time.Duration) time.Duration {
	if done == 0 {
		return first
	}
	for _, d := range more {
		if d > done {
			return d
		}
	}
	return 0
}

// onceDone is the last of the times that is not after since, what has
// passed of them; done where none is.
func onceDone(first time.Duration, more []time.Duration, done, since time.Duration) time.Duration {
	if first > 0 && first <= since {
		done = max(done, first)
	}
	for _, d := range more {
		if d <= since {
			done = max(done, d)
		}
	}
	return done
}

// target is the next time name's timers name, or zero.
func (m *MonoStarter) target(name string) (time.Time, monoConf) {
	s := m.set.FindService(name, false)
	if s == nil {
		return time.Time{}, monoConf{}
	}
	c := m.conf(s)
	var target time.Time
	if d := onceNext(c.boot, c.bootMore, m.bootDone[name]); d > 0 {
		target = m.bootTime.Add(d)
	}
	earliest := func(t time.Time) {
		if target.IsZero() || t.Before(target) {
			target = t
		}
	}
	if c.active > 0 && !c.running {
		base := c.started
		if f := m.lastFire[name]; f.After(base) {
			base = f
		}
		if !base.IsZero() {
			earliest(base.Add(c.active))
		}
	}
	if at, d := m.armedAt[name], onceNext(c.onActive, c.onActiveMore, m.activeDone[name]); d > 0 && !at.IsZero() {
		earliest(at.Add(d))
	}
	if c.inactive > 0 && !c.inactiveSince.IsZero() {
		base := c.inactiveSince
		if f := m.lastFire[name]; f.After(base) {
			base = f
		}
		earliest(base.Add(c.inactive))
	}
	return target, c
}

func (m *MonoStarter) arm(name string) {
	if t := m.timers[name]; t != nil {
		t.Stop()
		delete(m.timers, name)
	}
	target, c := m.target(name)
	if target.IsZero() {
		m.note(name, time.Time{})
		return
	}
	elapse := target.Add(timerJitter(name, c.delay, c.fixed))
	m.note(name, elapse)
	wait := elapse.Sub(m.now())
	var t *time.Timer
	t = crashguard.AfterFunc("service.arm timer", max(wait, 0), func() { m.do(func() { m.fired(name, t, target) }) })
	m.timers[name] = t
}

// note writes on name's record when its armed timer elapses (zero: none
// is armed) and the last start a monotonic timer made, for show and
// slinitctl list-timers: the starter alone knows when
// start-on-active-sec was armed and what it last fired.
func (m *MonoStarter) note(name string, next time.Time) {
	s := m.set.FindService(name, false)
	if s == nil {
		return
	}
	m.set.queueMu.Lock()
	r := s.Record()
	r.monoNextElapse, r.monoLastTrigger = next, m.lastFire[name]
	m.set.queueMu.Unlock()
}

// fired is a timer's elapse, on the goroutine.
func (m *MonoStarter) fired(name string, t *time.Timer, target time.Time) {
	if m.timers[name] != t {
		return // replaced or removed since
	}
	delete(m.timers, name)
	now := m.now()
	// Started since it was armed (an operator's start moved the
	// interval on): arm again for the new time instead.
	if t2, _ := m.target(name); t2.After(target) && t2.After(now) {
		m.arm(name)
		return
	}
	_, c := m.target(name)
	if d := onceDone(c.boot, c.bootMore, m.bootDone[name], now.Sub(m.bootTime)); d > 0 {
		m.bootDone[name] = d
	}
	if at := m.armedAt[name]; !at.IsZero() {
		if d := onceDone(c.onActive, c.onActiveMore, m.activeDone[name], now.Sub(at)); d > 0 {
			m.activeDone[name] = d
		}
	}
	m.lastFire[name] = now
	m.fires++
	m.arm(name)
	if s := m.set.FindService(name, false); s != nil {
		m.set.timerFire(s, "a monotonic timer", func(r *ServiceRecord) bool {
			return r.startOnBootSec > 0 || r.startOnUnitActiveSec > 0 ||
				r.startOnActiveSec > 0 || r.startOnUnitInactiveSec > 0
		})
	}
}
