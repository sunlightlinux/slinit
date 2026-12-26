package service

import (
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// start-on-calendar: start the service at the times a systemd-style
// calendar expression names, as a systemd timer with OnCalendar= starts
// its unit. An activation directive on the service, like start-on-path-*
// and start-on-mount: the service runs as itself, with its own sandbox
// and settings, where cron-command runs a command beside a service.
// One already running is left alone, as a timer that elapses for an
// active unit does nothing. Pair it with manual = yes for a service the
// calendar alone should start, as for path activation.
//
// CalendarStarter keeps one timer per service, by name: armed when the
// service is loaded, re-armed after each firing for the next time the
// expression names, removed when it is unloaded. A reload that keeps
// the expression re-arms it; one that drops it removes the timer.
//
// The times are wall-clock times, and a Go timer counts on the monotonic
// clock: when the wall clock is stepped or the time zone changes,
// ClockChanged (from a ClockWatcher) arms every timer again for the
// time the expression names on the new clock, as systemd does.
//
// start-on-calendar-randomized-offset moves every time the expression
// names by a stable offset, and start-on-calendar-fixed-random-delay
// takes the randomized delay from the same stable hash instead of
// drawing it (timerhash.go). start-on-clock-change and
// start-on-timezone-change start the service on those events
// (ClockEvent), with or without a calendar.

// CalendarStarter fires start-on-calendar. Its methods are safe for
// concurrent use; it takes no service lock while holding its own.
type CalendarStarter struct {
	set    *ServiceSet
	logger ServiceLogger

	mu     sync.Mutex
	timers map[string]*time.Timer
	// nominal is the time the expression named for each armed timer,
	// before its randomized delay: a re-arm inside that delay must not
	// lose the run (Add).
	nominal map[string]time.Time
	// stopped is a time a Remove caught inside its randomized delay
	// (stopped before firing, the time named past), for the Add a
	// reload makes right after (Remove, then Add).
	stopped map[string]stoppedRun
	timings map[string]calTiming // each armed timer's delay and offset
	// onChange: the services start-on-clock-change or
	// start-on-timezone-change starts, by name.
	onChange map[string]clockTriggers
	// specs and bases are each calendar timer's expression and the time
	// its next was reckoned from, for ClockChanged; a timer that starts
	// the service at once (a catch-up) has none.
	specs map[string]*CalendarSpec
	bases map[string]time.Time
	// zone is the time zone the expressions are reckoned in: time.Local
	// until ClockChanged hands another.
	zone atomic.Pointer[time.Location]
	now  func() time.Time // for tests
	// ran is the last start of each persistent service by its calendar,
	// for when its record cannot be written: a reload would catch up the
	// same missed time again.
	ran map[string]time.Time
	// ahead is a record found later than now, by a service whose clock
	// was behind when it was armed (no battery-backed one): the last
	// start, once the clock is set (rearmLocked).
	ahead map[string]time.Time
	wake  wakeAlarm
}

// NewCalendarStarter returns a starter for the services of ss.
func NewCalendarStarter(ss *ServiceSet, logger ServiceLogger) *CalendarStarter {
	c := &CalendarStarter{set: ss, logger: logger, timers: map[string]*time.Timer{}, nominal: map[string]time.Time{},
		stopped: map[string]stoppedRun{}, timings: map[string]calTiming{},
		specs: map[string]*CalendarSpec{}, bases: map[string]time.Time{}, onChange: map[string]clockTriggers{}, ran: map[string]time.Time{}, ahead: map[string]time.Time{}, wake: wakeAlarm{fd: -1}}
	c.zone.Store(time.Local)
	c.now = func() time.Time { return time.Now().In(c.zone.Load()) }
	ss.calendar.Store(c)
	return c
}

// calendarReloadGap is how long the Add of a reload may come after its
// Remove for a run due in between to be made.
const calendarReloadGap = 5 * time.Second

type stoppedRun struct {
	missed time.Time
	delay  time.Duration
}

// calTiming is how a service's calendar times are moved: by the
// randomized delay (drawn at each time, or the stable one), and by the
// stable offset.
type calTiming struct {
	delay  time.Duration // start-on-calendar-randomized-delay
	fixed  bool          // start-on-calendar-fixed-random-delay
	offset time.Duration // start-on-calendar-randomized-offset
	due    time.Time     // when the armed timer elapses, its delay in (PendingRun)
	wake   bool          // start-on-calendar-wake (wakealarm.go)
}

func calTimingOf(r *ServiceRecord) calTiming {
	return calTiming{delay: r.startOnCalendarDelay, fixed: r.startOnCalendarFixedDelay, offset: r.startOnCalendarOffset, wake: r.startOnCalendarWake}
}

// jitter is the delay for this time.
func (tm calTiming) jitter(name string) time.Duration { return timerJitter(name, tm.delay, tm.fixed) }

// offsetFor is the offset of every time for the service name.
func (tm calTiming) offsetFor(name string) time.Duration { return TimerOffset(name, tm.offset) }

// clockTriggers: start-on-clock-change, start-on-timezone-change.
type clockTriggers struct{ clock, zone bool }

// calendarNextAfter is the first time spec names after from, every
// time moved by off: systemd reckons from before the offset and adds
// it after (timer_enter_waiting), so a time fired late is not taken
// for the next.
func calendarNextAfter(spec *CalendarSpec, from time.Time, off time.Duration) time.Time {
	next := spec.NextAfter(from.Add(-off))
	if next.IsZero() {
		return next
	}
	return next.Add(off)
}

// Add arms svc's start-on-calendar, replacing an earlier timer of the
// same name; a service without one only has an earlier timer removed.
func (c *CalendarStarter) Add(svc Service) {
	name := svc.Name()
	r := svc.Record()
	spec := r.StartOnCalendar()
	trig := clockTriggers{r.startOnClockChange, r.startOnTimezoneChange}
	c.mu.Lock()
	defer c.mu.Unlock()
	if trig.clock || trig.zone {
		c.onChange[name] = trig
	} else {
		delete(c.onChange, name)
	}
	// A timer stopped before it fired, for a time already past: the
	// reload came inside the randomized delay. That run is due; systemd
	// reckons from the last trigger and so starts it at once.
	var missed time.Time
	if t := c.timers[name]; t != nil {
		// Or it has fired and waits for c.mu: a timer that is still the
		// service's has not started it yet, and finds itself replaced.
		t.Stop()
		if !c.nominal[name].IsZero() && !c.nominal[name].After(c.now()) {
			missed = c.nominal[name]
		}
		delete(c.timers, name)
		delete(c.nominal, name)
	}
	delete(c.specs, name)
	delete(c.bases, name)
	// Or one the Remove of this reload stopped: due if still within the
	// delay it was waiting out, and stale (a real unload, long ago)
	// after.
	if st, ok := c.stopped[name]; ok {
		delete(c.stopped, name)
		if missed.IsZero() && !c.now().After(st.missed.Add(st.delay)) {
			missed = st.missed
		}
	}
	if spec == nil {
		return
	}
	tm := calTimingOf(r)
	if !missed.IsZero() {
		c.armMissedLocked(name, spec, tm, missed)
		return
	}
	if r.startOnCalendarPersistent {
		c.armCatchUpLocked(name, spec, tm)
		return
	}
	c.armLocked(name, spec, tm)
}

// armCatchUpLocked is start-on-calendar-persistent, systemd's
// Persistent=: a time the expression named since the last recorded
// start, while slinit was not running, starts the service now; then the
// calendar is armed as usual. The record is read when this timer fires,
// not at load, and the timer is the service's one, so a second Add
// (a reload) replaces it rather than catch up twice. With no record
// nothing is caught up, as in systemd, and one is made (recordFirst).
func (c *CalendarStarter) armCatchUpLocked(name string, spec *CalendarSpec, tm calTiming) {
	var t *time.Timer
	t = crashguard.AfterFunc("service.armCatchUpLocked timer", 0, func() {
		c.mu.Lock()
		if c.timers[name] != t {
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		// Without c.mu: a reload's Add and show take it under the
		// scheduling lock, and the read can hang with /var.
		last, ok := c.set.readNameStamp(calendarStampPath, name)
		c.mu.Lock()
		if c.timers[name] != t {
			c.mu.Unlock()
			return // replaced or removed meanwhile
		}
		last, ok = c.lastRunLocked(name, last, ok)
		missed := time.Time{}
		if ok {
			missed = c.missedSince(spec, last, tm.offsetFor(name))
		}
		c.armLocked(name, spec, tm)
		if ok && last.After(c.now()) {
			c.ahead[name] = last
		} else {
			delete(c.ahead, name)
		}
		c.mu.Unlock()
		if !ok {
			c.set.WhenBooted(func() { c.recordFirst(name) })
			return
		}
		if missed.IsZero() || !missed.Before(c.now()) {
			return
		}
		c.logger.Info("Service '%s': start-on-calendar catch-up (missed %v)", name, missed)
		if s := c.set.FindService(name, false); s != nil && c.set.calendarFire(s) {
			c.stamp(s)
		}
	})
	c.timers[name] = t
	delete(c.specs, name)
	delete(c.bases, name)
}

// lastRunLocked is the last calendar start of name: last, the one recorded
// (ok is false for none), or a later one whose record could not be written.
func (c *CalendarStarter) lastRunLocked(name string, last time.Time, ok bool) (time.Time, bool) {
	if ran := c.ran[name]; ran.After(last) && !ran.After(c.now()) {
		return ran, true
	}
	return last, ok
}

// recordFirst makes the record of a persistent timer that has none, once
// the boot is over, as systemd makes the stamp file of a timer that has
// never run (timer_start): the times missed from now on are caught up.
// Without it a job was caught up only after a first run at its own time,
// which on a machine off at that time every night never came.
//
// Not at load: that may be before the file system with /var is mounted,
// and the record made then is hidden by the mount, found again, ever
// older, at each boot, and caught up at each. For the same reason a
// record may be there now that was not at load: it is used now.
func (c *CalendarStarter) recordFirst(name string) {
	s := c.set.FindService(name, false)
	if s == nil {
		return
	}
	c.mu.Lock()
	spec := c.specs[name]
	if spec == nil || !c.ran[name].IsZero() {
		// Removed, about to start, or started by its calendar since,
		// which recorded it.
		c.mu.Unlock()
		return
	}
	c.mu.Unlock()
	last, ok := c.set.readNameStamp(calendarStampPath, name) // as in armCatchUpLocked
	c.mu.Lock()
	if c.specs[name] != spec || !c.ran[name].IsZero() {
		c.mu.Unlock()
		return
	}
	missed := time.Time{}
	if ok {
		missed = c.missedSince(spec, last, c.timings[name].offsetFor(name))
	}
	c.mu.Unlock()
	if !ok {
		c.record(name, c.now())
		return
	}
	if missed.IsZero() || !missed.Before(c.now()) {
		return
	}
	c.logger.Info("Service '%s': start-on-calendar catch-up (missed %v)", name, missed)
	if c.set.calendarFire(s) {
		c.stamp(s)
	}
}

// missedSince is the first time spec names after the recorded run last, in
// the zone the calendar is reckoned in now: the record has the offset it
// was written with, and 03:00 at that offset may be 02:00 here.
func (c *CalendarStarter) missedSince(spec *CalendarSpec, last time.Time, off time.Duration) time.Time {
	return calendarNextAfter(spec, last.In(c.now().Location()), off)
}

// CalendarStampPath is calendarStampPath, for slinitctl list-timers.
func CalendarStampPath(name string) string { return calendarStampPath(name) }

// ReadCalendarStamp reads the last recorded calendar start of name.
func ReadCalendarStamp(name string) (time.Time, bool) { return readStamp(calendarStampPath(name)) }

// calendarStampPath is where the last start of a persistent
// start-on-calendar is kept: a directory of its own under
// cron-persistent's, whose records are named after services too.
func calendarStampPath(name string) string {
	return filepath.Join(cronPersistDir, "calendar", strings.ReplaceAll(name, "/", "_"))
}

// stamp records now as s's last calendar start, when it is persistent.
func (c *CalendarStarter) stamp(s Service) {
	var persistent bool
	c.set.WithGraphLock(func() { persistent = s.Record().startOnCalendarPersistent })
	if !persistent {
		return
	}
	c.mu.Lock()
	now := c.now()
	c.ran[s.Name()] = now
	c.mu.Unlock()
	c.record(s.Name(), now)
}

func (c *CalendarStarter) record(name string, t time.Time) {
	if err := c.set.writeNameStamp(calendarStampPath, name, t); err != nil {
		c.logger.Error("Service '%s': start-on-calendar-persistent: %v", name, err)
	}
}

// PendingRun is when the service starts for a time of its calendar that has
// gone by, the randomized delay of that start not yet over; the zero time
// when no start is waiting so.
func (c *CalendarStarter) PendingRun(name string) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nominal[name]; c.timers[name] == nil || n.IsZero() || n.After(c.now()) {
		return time.Time{}
	}
	return c.timings[name].due
}

// Remove disarms the service's timer.
func (c *CalendarStarter) Remove(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.timers[name]; t != nil {
		t.Stop() // as in Add
		if !c.nominal[name].IsZero() && !c.nominal[name].After(c.now()) {
			c.stopped[name] = stoppedRun{c.nominal[name], c.timings[name].delay + calendarReloadGap}
		}
		delete(c.timers, name)
	}
	delete(c.nominal, name)
	delete(c.timings, name)
	delete(c.onChange, name)
	delete(c.specs, name)
	delete(c.bases, name)
	delete(c.ahead, name)
	c.wakeLocked()
}

// armMissedLocked starts the service at once for missed, a time the
// expression named that a re-arm caught inside its randomized delay,
// then arms the calendar after it.
func (c *CalendarStarter) armMissedLocked(name string, spec *CalendarSpec, tm calTiming, missed time.Time) {
	var t *time.Timer
	t = crashguard.AfterFunc("service.armMissedLocked timer", 0, func() {
		c.mu.Lock()
		if c.timers[name] != t {
			c.mu.Unlock()
			return
		}
		c.armAfterLocked(name, spec, missed, tm)
		c.mu.Unlock()
		if s := c.set.FindService(name, false); s != nil && c.set.calendarFire(s) {
			c.stamp(s)
		}
	})
	c.timers[name] = t
	c.nominal[name] = missed
	c.timings[name] = tm
	delete(c.specs, name)
	delete(c.bases, name)
}

// Close disarms every timer.
func (c *CalendarStarter) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for n, t := range c.timers {
		t.Stop()
		delete(c.timers, n)
	}
	c.wakeLocked()
	if c.wake.fd >= 0 {
		unix.Close(c.wake.fd)
		c.wake.fd = -1
	}
}

func (c *CalendarStarter) armLocked(name string, spec *CalendarSpec, tm calTiming) {
	c.armAfterLocked(name, spec, time.Time{}, tm)
}

// calendarJitter is the random part of start-on-calendar-randomized-delay, in
// [0, delay): systemd's RandomizedDelaySec=, drawn at each time so a
// fleet does not start the job at the same instant. A var for tests.
var calendarJitter = func(delay time.Duration) time.Duration {
	if delay <= 0 {
		return 0
	}
	return time.Duration(rand.Int64N(int64(delay)))
}

// timerJitter is the randomized delay of a timer of the service name:
// drawn (calendarJitter), or with fixed
// (start-on-calendar-fixed-random-delay) the one the stable hash names,
// the same at every time and every boot, as systemd's
// FixedRandomDelay=.
func timerJitter(name string, delay time.Duration, fixed bool) time.Duration {
	if delay <= 0 {
		return 0
	}
	if fixed {
		return TimerFixedDelay(name, delay)
	}
	return calendarJitter(delay)
}

// armAfterLocked arms the timer for the first time the expression names
// after now, and after fired, the time just fired for: a wall clock
// stepped back while the timer ran would otherwise name that same time
// again, and the job run twice.
func (c *CalendarStarter) armAfterLocked(name string, spec *CalendarSpec, fired time.Time, tm calTiming) {
	now := c.now()
	c.armFromLocked(name, spec, calendarFrom(now, fired), now, tm)
}

// armFromLocked arms the timer for the first time the expression names
// after from (moved by the offset); one already past (from before now)
// starts the service at once.
func (c *CalendarStarter) armFromLocked(name string, spec *CalendarSpec, from, now time.Time, tm calTiming) {
	next := calendarNextAfter(spec, from, tm.offsetFor(name))
	if next.IsZero() {
		c.logger.Error("Service '%s': start-on-calendar names no future time", name)
		// The timer that fired last, if any, has made its run.
		delete(c.timers, name)
		delete(c.nominal, name)
		c.wakeLocked()
		return
	}
	// Up to delay later. The time after it is the expression's next
	// after the late start (nextCalendarFire takes the later of now and
	// next), as systemd reckons from the last trigger: a delay longer
	// than the interval skips a time, there as here.
	var t *time.Timer
	due := next.Add(tm.jitter(name))
	t = crashguard.AfterFunc("service.armFromLocked timer", due.Sub(now), func() {
		c.mu.Lock()
		if c.timers[name] != t {
			c.mu.Unlock() // replaced or removed since
			return
		}
		c.armAfterLocked(name, spec, next, tm)
		c.mu.Unlock()
		// By name: a reload that changed the type replaced the record.
		if s := c.set.FindService(name, false); s != nil && c.set.calendarFire(s) {
			c.stamp(s)
		}
	})
	c.timers[name] = t
	c.nominal[name] = next
	armed := tm
	armed.due = due
	c.timings[name] = armed
	c.specs[name] = spec
	c.bases[name] = from
	c.wakeLocked()
}

// ClockChanged arms every calendar timer again after the wall clock was
// stepped or the time zone changed (zone, the one to reckon in from
// now on), for the first time its expression names after the time it
// was reckoned from, on the new clock: as systemd's timer_time_change,
// a step forward over a time the expression names starts the service
// once, at once; a reckoning time the step left in the future is
// brought back to now, so the times are named again from there. A timer
// firing right now is left to its own re-arm, which reads the new clock.
func (c *CalendarStarter) ClockChanged(zone *time.Location) {
	if zone != nil {
		c.zone.Store(zone)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rearmLocked(nil)
}

// rearmLocked is ClockChanged's re-arm; the timers of the services in
// startedNow are reckoned from now, the time they are started for the
// change itself (ClockEvent).
func (c *CalendarStarter) rearmLocked(startedNow map[string]bool) {
	now := c.now()
	for name, spec := range c.specs {
		t := c.timers[name]
		if t == nil || !t.Stop() {
			continue
		}
		from := c.bases[name]
		if last := c.ahead[name]; last.After(from) && !last.After(now) {
			// The step is the clock being set right: not due again
			// for a time the job has run for.
			from = last
		}
		if from.After(now) || startedNow[name] {
			from = now
		}
		c.armFromLocked(name, spec, from.In(now.Location()), now, c.timings[name])
	}
}

// ClockEvent is ClockChanged for a ClockWatcher event, which also
// starts the services start-on-clock-change (a step) or
// start-on-timezone-change (a zone change) names, as systemd's
// OnClockChange= and OnTimezoneChange= trigger their unit
// (timer_time_change, timer_timezone_change): through timerFire, so a
// service up is left alone and a finished scripted job is run again.
// Their calendar, if any, is reckoned again from now, as systemd
// reckons from that trigger: a step forward over a time the expression
// names does not start them a second time.
func (c *CalendarStarter) ClockEvent(zone *time.Location, ev ClockEvent) {
	if zone != nil {
		c.zone.Store(zone)
	}
	c.mu.Lock()
	start := map[string]bool{}
	for name, trig := range c.onChange {
		if (ev == ClockStepped && trig.clock) || (ev == ClockZoneChanged && trig.zone) {
			start[name] = true
		}
	}
	c.rearmLocked(start)
	c.mu.Unlock()
	what := "start-on-clock-change"
	if ev == ClockZoneChanged {
		what = "start-on-timezone-change"
	}
	for name := range start {
		s := c.set.FindService(name, false)
		if s == nil {
			continue
		}
		armed := func(r *ServiceRecord) bool { return r.startOnClockChange }
		if ev == ClockZoneChanged {
			armed = func(r *ServiceRecord) bool { return r.startOnTimezoneChange }
		}
		if c.set.timerFire(s, what, armed) {
			c.stamp(s)
		}
	}
}

// nextCalendarFire is the first time spec names after now and after
// fired (see armAfterLocked).
func nextCalendarFire(spec *CalendarSpec, now, fired time.Time) time.Time {
	return spec.NextAfter(calendarFrom(now, fired))
}

// calendarFrom is the time the next is reckoned from: the later of now
// and fired.
func calendarFrom(now, fired time.Time) time.Time {
	if fired.After(now) {
		return fired
	}
	return now
}

// calendarFire starts s for its start-on-calendar: a stopped service is
// started, and one that is stopping once it has; a scripted one that is STARTED has run its command and stays
// STARTED, as a oneshot with RemainAfterExit= would, so it is restarted
// to run the job again, as systemd runs a finished oneshot again; any
// other running service is left alone, as a timer that elapses for an
// active unit does nothing.
//
// The job's run again is not a restart: it is not counted as one, nor
// cascades to what is part of it (rerunJob); and a job a running
// service depends on (hard) is not run again, since its stop would
// wait for that service or take it down, where starting a finished
// oneshot leaves the units after it alone in systemd. Reports whether
// it started or ran anything.
func (ss *ServiceSet) calendarFire(s Service) bool {
	return ss.timerFire(s, "start-on-calendar", func(r *ServiceRecord) bool { return r.startOnCalendar != nil })
}

// timerFire is calendarFire for any timer: what names the timer in the
// log, and armed reports, under queueMu, whether the service still has
// it (a reload may have cleared it).
func (ss *ServiceSet) timerFire(s Service, what string, armed func(*ServiceRecord) bool) bool {
	ss.queueMu.Lock()
	defer ss.queueMu.Unlock()
	r := s.Record()
	if !armed(r) || ss.IsShuttingDown() {
		// Cleared by a reload meanwhile; or a shutdown, checked under
		// queueMu as StartServiceUnlessShuttingDown does, so it cannot
		// begin between the check and the start.
		return false
	}
	if r.markedDown {
		// The operator's down marker: only an explicit start lifts it,
		// as for on-failure's starts.
		ss.logger.Info("Service '%s': %s fired; marked down, so not started", s.Name(), what)
		return false
	}
	if r.pinnedStopped {
		// Start does nothing for it. Reported as started, the run was
		// recorded, and a persistent timer did not catch it up once the
		// pin was gone.
		ss.logger.Info("Service '%s': %s fired; pinned stopped, so not started", s.Name(), what)
		return false
	}
	_, scripted := s.(*ScriptedService)
	env := timerTriggerEnv(s.Name())
	switch st := r.state.Load(); {
	case st == StateStarted && (r.startSkipped || scripted) && !r.IsStartPinned() && r.hardDependentUp() != "":
		// Its stop would wait for that service to stop, or take it
		// down: neither is what a timer does to the units after a
		// oneshot, or after a unit a condition skipped.
		ss.logger.Info("Service '%s': %s fired; '%s' depends on it and is up, so the job is not run again",
			s.Name(), what, r.hardDependentUp())
		return false
	case st == StateStarted && r.startSkipped && !r.IsStartPinned():
		// A condition skipped the last start: systemd checks the
		// conditions again at every elapse, so start it over.
		ss.logger.Info("Service '%s': %s fired; checking its conditions again", s.Name(), what)
		r.rerunJob = true
		r.tellNext(env)
		r.Restart()
	case st == StateStopped:
		ss.logger.Info("Service '%s': %s fired", s.Name(), what)
		r.startWith(env)
	case st == StateStopping && r.desired.Load() == StateStopped:
		// On its way down for good: started once it is, as systemd
		// queues the start behind the stop. Left alone, the run was
		// lost until the next time.
		ss.logger.Info("Service '%s': %s fired; starting it once it has stopped", s.Name(), what)
		r.wantNewRun()
		r.startWith(env)
	case st == StateStarted && scripted:
		if r.IsStartPinned() {
			ss.logger.Info("Service '%s': %s fired; pinned started, so the job is not run again", s.Name(), what)
			return false
		}
		ss.logger.Info("Service '%s': %s fired; running the job again", s.Name(), what)
		r.rerunJob = true
		r.tellNext(env)
		r.Restart()
	default:
		return false
	}
	ss.processQueuesLocked()
	return true
}

// hardDependentUp names a service that is up, or on its way up or down,
// and has a hard dependency on sr; "" when there is none. Caller holds
// queueMu.
func (sr *ServiceRecord) hardDependentUp() string {
	for _, d := range sr.dependents {
		if d.IsHard() && d.From.State() != StateStopped {
			return d.From.Name()
		}
	}
	return ""
}
