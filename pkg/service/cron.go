package service

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/statefile"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// cronPersistDir is the directory where CronRunner writes lastRun
// timestamps for services marked cron-persistent=yes. Overridable
// via SetCronPersistDir for tests / user-mode instances.
var cronPersistDir = "/var/lib/slinit/cron"

// UserCronPersistDir is the record directory of a user instance
// (slinit --user): $XDG_STATE_HOME/slinit/cron, or
// ~/.local/state/slinit/cron; "" with no home. slinitctl list-timers
// reads a user daemon's calendar records there.
func UserCronPersistDir() string {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return xdg + "/slinit/cron"
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home + "/.local/state/slinit/cron"
}

// SetCronPersistDir overrides the on-disk lastRun store location.
// Meant for tests and user-mode daemons where /var/lib/slinit is
// unwritable; production use should stick with the default.
func SetCronPersistDir(dir string) { cronPersistDir = dir }

// CronRunner manages a periodic sub-task for a service.
// When the parent service reaches STARTED, Start() is called to begin
// the periodic execution. Stop() blocks until any in-progress execution
// completes, then returns.
//
// Two scheduling modes:
//
//   - Interval mode (default): runs every `interval` duration.
//   - Calendar mode: when `calendar != nil`, fire times are derived from
//     a systemd-style OnCalendar expression. `interval` is unused.
//
// Optional modifiers, all of which apply to both modes:
//
//   - randomizedDelay: an upper bound on jitter added to each fire time,
//     drawn uniformly from [0, d).
//   - fixedRandomDelay: draw that offset once, from the machine-id and
//     the service name, instead of per fire. systemd FixedRandomDelay=.
//   - accuracy: snap fire times up to a bucket so timers coalesce.
//   - persistent: if a fire was missed while the daemon was down, run
//     once immediately on startup to catch up. The last-run instant is
//     kept on disk under cronPersistDir, so catch-up survives a reboot.
type CronRunner struct {
	command         []string
	interval        time.Duration
	delay           time.Duration
	onError         string // "continue" (default) or "stop"
	calendar        *CalendarSpec
	randomizedDelay time.Duration
	// accuracy: snap computed fire times to a multiple of this duration
	// so many timers coalesce onto a small set of wake-ups. 0 = no
	// coalescing (fire at exact calendar match). Matches systemd
	// AccuracySec= semantics: the effective fire time is picked from
	// [nominal, nominal + accuracy) so a fleet averages out.
	accuracy   time.Duration
	persistent bool
	lastRun    time.Time
	// ran: the last runOnce ran the command. Only the loop uses it.
	ran bool
	// left is a run that did not end when it was killed. Likewise.
	left leftBehind

	// fixedRandomDelay pins the jitter offset for the life of the host
	// instead of redrawing it. fixedOffset caches the derived value;
	// both are touched only from the cron loop goroutine.
	fixedRandomDelay bool
	fixedOffset      time.Duration
	fixedOffsetSet   bool

	svc    Service // parent service (for logging context)
	logger ServiceLogger

	mu      sync.Mutex
	running bool          // true while a cron-command execution is in progress
	stopCh  chan struct{} // closed to signal the cron loop to exit
	doneCh  chan struct{} // closed when the cron loop has fully exited
	// startPending is a Start made while a stopped loop was still
	// finishing its run. The loop starts its successor as it exits, so
	// Start never waits: it is called under the queue lock.
	startPending bool
}

// Schedule describes when the task runs, for the log. A calendar runner has no
// interval: printing its zero value read as a task in a tight loop.
func (cr *CronRunner) Schedule(now time.Time) string {
	if cr.calendar == nil {
		return fmt.Sprintf("interval=%v", cr.interval)
	}
	return "calendar, next at " + cr.calendar.NextAfter(now).Format("2006-01-02 15:04:05")
}

// runCronCommand runs one cron command. A variable so a test can have it
// fail as it does when slinit has no descriptor left.
var runCronCommand = process.RunAdhocStarted

// NewCronRunner creates a new CronRunner in interval mode.
func NewCronRunner(svc Service, cmd []string, interval, delay time.Duration, onError string, logger ServiceLogger) *CronRunner {
	if onError == "" {
		onError = "continue"
	}
	if interval <= 0 {
		interval = 60 * time.Second
	}
	return &CronRunner{
		command:  cmd,
		interval: interval,
		delay:    delay,
		onError:  onError,
		svc:      svc,
		logger:   logger,
	}
}

// NewCalendarCronRunner creates a new CronRunner in calendar mode. The
// command is invoked at every instant matching `calendar`. Optional
// `randomizedDelay` (>=0) adds uniform jitter to each fire time;
// `persistent` enables catch-up on startup when a fire was missed.
func NewCalendarCronRunner(
	svc Service, cmd []string, calendar *CalendarSpec,
	randomizedDelay time.Duration, persistent bool,
	onError string, logger ServiceLogger,
) *CronRunner {
	if onError == "" {
		onError = "continue"
	}
	return &CronRunner{
		command:         cmd,
		calendar:        calendar,
		randomizedDelay: randomizedDelay,
		persistent:      persistent,
		onError:         onError,
		svc:             svc,
		logger:          logger,
	}
}

// SetAccuracy configures wake-up coalescing. When non-zero, each
// computed fire time is snapped up to a multiple of `d` (0 disables).
// Matches systemd AccuracySec=. Safe to call before Start().
func (cr *CronRunner) SetAccuracy(d time.Duration) { cr.accuracy = d }

// SetRandomizedDelay sets the jitter bound and whether the offset is
// fixed per host. Interval mode gets its modifiers this way; calendar
// mode can take the bound through NewCalendarCronRunner as well, and
// this overrides it. Safe to call before Start().
func (cr *CronRunner) SetRandomizedDelay(d time.Duration, fixed bool) {
	cr.randomizedDelay = d
	cr.fixedRandomDelay = fixed
}

// SetPersistent enables missed-fire catch-up from the on-disk last-run
// record. Safe to call before Start().
func (cr *CronRunner) SetPersistent(b bool) { cr.persistent = b }

// cronStopWait is how long a stopping runner lets a run finish by itself, and
// cronStopGrace how long a run told to end gets between SIGTERM and SIGKILL.
// Variables for the tests. The wait holds a shutdown back, so it has a limit;
// killing at once would be the worst moment to interrupt a system update.
//
// Atomic because a test changes them while a runner left over from an
// earlier test may still read them.
var cronStopWait, cronStopGrace atomicDuration

func init() {
	cronStopWait.Store(time.Minute)
	cronStopGrace.Store(10 * time.Second)
}

// atomicDuration is a time.Duration safe for concurrent Load and Store.
type atomicDuration struct{ v atomic.Int64 }

func (d *atomicDuration) Load() time.Duration   { return time.Duration(d.v.Load()) }
func (d *atomicDuration) Store(x time.Duration) { d.v.Store(int64(x)) }

// Start launches the periodic execution goroutine. Safe to call from any
// goroutine, and again after Stop: a service restarted used to come back with
// a runner that refused to start, so its task never ran again until a reboot.
//
// A Start while a stopped loop still finishes its run does not wait for it:
// the next loop begins when that one exits.
func (cr *CronRunner) Start() {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.stopCh != nil {
		select {
		case <-cr.doneCh: // stopped and exited, or ended by on-error=stop
		default:
			select {
			case <-cr.stopCh:
				cr.startPending = true // stopped, still exiting
			default:
				// already running
			}
			return
		}
	}
	cr.stopCh = make(chan struct{})
	cr.doneCh = make(chan struct{})
	crashguard.Go("service.Start/loop", cr.loop)
}

// active reports whether the loop is running and has not been told to stop.
func (cr *CronRunner) active() bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.stopCh == nil {
		return false
	}
	select {
	case <-cr.stopCh:
		return false
	case <-cr.doneCh:
		return false
	default:
		return true
	}
}

// Stop signals the cron loop to exit and waits for a command under way, which
// has cronStopWait to finish before it is ended (see executeCommand). Safe to
// call multiple times.
//
// The state machine must not call it: it holds the queue lock, and a minute's
// wait there froze PID 1 for every other request. It uses signalStop.
func (cr *CronRunner) Stop() {
	if done := cr.signalStop(); done != nil {
		<-done
	}
}

// signalStop tells the loop to exit, cancels a pending Start, and returns
// without waiting. The channel it returns is closed once the loop has exited;
// nil means there was never a loop.
func (cr *CronRunner) signalStop() <-chan struct{} {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	cr.startPending = false
	if cr.stopCh == nil {
		return nil
	}
	select {
	case <-cr.stopCh:
		// already stopped
	default:
		close(cr.stopCh)
	}
	return cr.doneCh
}

// IsRunning returns true if a cron-command is currently executing.
func (cr *CronRunner) IsRunning() bool {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return cr.running
}

func (cr *CronRunner) loop() {
	defer cr.loopExited()

	if cr.calendar != nil {
		cr.loopCalendar()
		return
	}
	cr.loopInterval()
}

// loopExited marks the loop gone and starts the next one if a Start came in
// while this one was finishing. Both under mu, so a Stop either cancels that
// Start or stops the loop it started.
func (cr *CronRunner) loopExited() {
	cr.mu.Lock()
	defer cr.mu.Unlock()
	close(cr.doneCh)
	if !cr.startPending {
		return
	}
	cr.startPending = false
	cr.stopCh = make(chan struct{})
	cr.doneCh = make(chan struct{})
	crashguard.Go("service.loopExited/loop", cr.loop)
}

// loopInterval drives the "every N seconds" schedule.
//
// Both modifiers used to be dropped here: jitter and persistence reached
// only the calendar loop, so `cron-interval` plus `cron-randomized-delay`
// did nothing at all. Jitter now applies to the initial delay and to
// every period, and a missed period is caught up from the on-disk record.
//
// Honouring cron-persistent for a monotonic schedule is a deliberate
// divergence: systemd's Persistent= applies to OnCalendar= only, because
// a monotonic timer has no absolute time to have missed. slinit keeps the
// last-run instant on disk either way, which makes "the period elapsed
// while we were down" a well-defined question — and answering it is what
// an operator writing `cron-interval = 24h` plainly means.
func (cr *CronRunner) loopInterval() {
	if cr.persistent {
		if t, ok := cr.readPersisted(); ok {
			cr.lastRun = t
		}
	}

	// A period that elapsed while the daemon was down: run now and skip
	// the initial delay, which exists to stagger a normal start rather
	// than to hold back a run that is already late.
	caughtUp := false
	if cr.persistent && !cr.lastRun.IsZero() {
		if missed := cr.lastRun.Add(cr.interval); missed.Before(time.Now()) {
			cr.logger.Info("Service '%s': cron catch-up (interval elapsed at %v while down)",
				cr.svc.Name(), missed.Format(time.RFC3339))
			if !cr.runOnce() {
				return
			}
			cr.persistRun(time.Now())
			caughtUp = true
		}
	}

	if !caughtUp {
		if d := cr.delay + cr.jitterFor(); d > 0 && !cr.sleep(d) {
			return
		}
		if !cr.runOnce() {
			return
		}
		cr.persistRun(time.Now())
	}

	// The ticker keeps the cadence anchored to the interval rather than to
	// how long each run took; jitter is an extra wait after each tick, so
	// a slow run cannot make the schedule drift. A jitter bound larger
	// than the interval therefore stretches the effective period — the
	// man page says to keep it smaller.
	ticker := time.NewTicker(cr.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			if j := cr.jitterFor(); j > 0 && !cr.sleep(j) {
				return
			}
			if !cr.runOnce() {
				return
			}
			cr.persistRun(time.Now())
		case <-cr.stopCh:
			return
		}
	}
}

type wallWait int

const (
	wallElapsed wallWait = iota // the time came
	wallChanged                 // the clock was stepped or the zone changed first
	wallBooted                  // the boot ended first
	wallStop                    // a stop was requested first
)

// sleepUntilWall waits until the wall-clock time t, or a clock change,
// or the end of the boot (booted, nil when that is not waited for), or a
// stop. A Go timer counts on the monotonic clock, so a step would
// otherwise go unnoticed.
func (cr *CronRunner) sleepUntilWall(t time.Time, changed, booted <-chan struct{}) wallWait {
	d := time.Until(t)
	if d <= 0 {
		return wallElapsed
	}
	tm := time.NewTimer(d)
	defer tm.Stop()
	select {
	case <-tm.C:
		return wallElapsed
	case <-changed:
		return wallChanged
	case <-booted:
		return wallBooted
	case <-cr.stopCh:
		return wallStop
	}
}

// sleep waits for d, reporting false if a stop was requested first.
func (cr *CronRunner) sleep(d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-cr.stopCh:
		return false
	}
}

// persist records a run instant when persistence is enabled, and does
// nothing otherwise, so callers need no condition of their own.
func (cr *CronRunner) persist(t time.Time) {
	if cr.persistent {
		cr.writePersisted(t)
	}
}

// persistRun records the run just made by runOnce, at t. One that did not take
// place (skipped, or commandNotRun) leaves the record as it was, for the
// next start to catch up, as a systemd timer whose unit could not be queued
// leaves its stamp. The schedule goes on from the time it was for all the same.
func (cr *CronRunner) persistRun(t time.Time) {
	if cr.ran {
		cr.persist(t)
	}
}

// jitterFor returns the offset to add to a nominal fire time. The
// configured value is an upper bound, never the offset itself.
func (cr *CronRunner) jitterFor() time.Duration {
	if cr.randomizedDelay <= 0 {
		return 0
	}
	if cr.fixedRandomDelay {
		return cr.stableJitter()
	}
	return time.Duration(rand.Int63n(int64(cr.randomizedDelay)))
}

// stableJitter derives an offset in [0, randomizedDelay) from the host's
// machine-id and the service name, so this host fires in the same slot
// every time while a fleet still spreads across the window. systemd's
// FixedRandomDelay=. Same FNV-1a-over-machine-id shape as
// ConditionFraction= in predicate.go, separator byte included, so the
// two features bucket independently.
//
// Derived on first use rather than at construction: PID 1 parses service
// descriptions before the filesystem holding /etc/machine-id is
// necessarily readable, and the first fire is always later than that.
func (cr *CronRunner) stableJitter() time.Duration {
	if cr.fixedOffsetSet {
		return cr.fixedOffset
	}
	cr.fixedOffsetSet = true

	mid, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		// Nothing stable to key on. One draw kept for the life of the
		// process still avoids the per-fire herding the directive is
		// about; it just cannot survive a restart.
		cr.fixedOffset = time.Duration(rand.Int63n(int64(cr.randomizedDelay)))
		cr.logger.Info(
			"Service '%s': cron-fixed-random-delay: /etc/machine-id: %v; "+
				"using a per-process offset of %v instead",
			cr.svc.Name(), err, cr.fixedOffset)
		return cr.fixedOffset
	}
	h := fnv.New32a()
	h.Write([]byte(strings.TrimSpace(string(mid))))
	h.Write([]byte{0})
	h.Write([]byte(cr.svc.Name()))
	cr.fixedOffset = time.Duration(uint64(h.Sum32()) % uint64(cr.randomizedDelay))
	return cr.fixedOffset
}

// snapToAccuracy moves a fire time up to the next accuracy bucket so many
// timers coalesce onto few wake-ups.
//
// Rounds up, where this used to truncate: systemd's AccuracySec= window
// is [nominal, nominal+accuracy], and firing before the time the operator
// wrote is wrong whatever it buys in coalescing. Buckets align to UTC, so
// in a zone whose offset is not a whole number of buckets the boundaries
// sit somewhere inside the hour — which costs nothing, since coalescing
// only needs every timer on the host to agree with the others.
func snapToAccuracy(t time.Time, acc time.Duration) time.Time {
	if acc <= 0 {
		return t
	}
	if b := t.Truncate(acc); b.Before(t) {
		return b.Add(acc)
	}
	return t
}

// nextAfterLastRun is the first time the calendar names after the recorded
// run, in the zone in force: the record has the offset it was written
// with, and 03:00 at that offset may be another hour here.
func (cr *CronRunner) nextAfterLastRun() time.Time {
	return cr.calendar.NextAfter(cr.lastRun.In(wallNow().Location()))
}

// catchUp runs the job once if the calendar named a time since the last
// recorded run and before now. The record it leaves is of this run, not of
// the time missed: with several missed, the next start found the second of
// them, and ran the job again, once per start until all were made up for.
// Returns false if the loop should exit.
func (cr *CronRunner) catchUp(now time.Time) bool {
	missed := cr.nextAfterLastRun()
	if missed.IsZero() || !missed.Before(now) {
		return true
	}
	cr.logger.Info("Service '%s': calendar catch-up (missed fire at %v)",
		cr.svc.Name(), missed)
	if !cr.runOnce() {
		return false
	}
	if cr.ran {
		cr.lastRun = now
	}
	cr.persistRun(now)
	return true
}

// loopCalendar computes successive fire times from the CalendarSpec.
// On startup, if persistent and lastRun indicates a missed fire, runs
// once immediately to catch up; otherwise sleeps until the next match.
// Random jitter (if configured) is added between fire times.
func (cr *CronRunner) loopCalendar() {
	now := time.Now()
	// Read the on-disk lastRun so catch-up survives a daemon restart or
	// soft-reboot. In-memory cr.lastRun overrides only when the on-disk
	// read fails (missing file, empty, unparseable) — the latter is
	// treated as "no previous run", which matches the first-boot case.
	if cr.persistent {
		if t, ok := cr.readPersisted(); ok {
			cr.lastRun = t
		}
	}
	// Catch-up: if persistent and the next scheduled fire after lastRun
	// is in the past, run now once before resuming.
	var booted chan struct{}
	if cr.persistent {
		if cr.lastRun.IsZero() {
			// No record: one is made, or found, once the boot is over
			// (see CalendarStarter.recordFirst).
			booted = make(chan struct{})
			cr.svc.Record().services.WhenBooted(func() { close(booted) })
		} else if !cr.catchUp(now) {
			return
		}
	}

	// from is the time the next is reckoned from: that of the last run,
	// not now, so that a wait cut short inside the randomized delay (by a
	// clock change, the end of the boot) does not lose the run it was for.
	from := wallNow()
	for {
		// The change channel is taken before the time is read, so a
		// change in between wakes the wait rather than being missed.
		changed := wallClockChange()
		now = wallNow()
		from = cr.reckonFrom(from, now)
		named := cr.calendar.NextAfter(from)
		next := named
		if next.IsZero() {
			// Spec has no future match — exit quietly. With a year
			// constraint this is the normal end of a one-shot date.
			return
		}
		// Jitter so a fleet does not herd onto the same instant, then
		// coalesce onto a bucket. Order matters: snapping last keeps the
		// guarantee that the fire is never earlier than the calendar
		// says, and a bucket coarser than the jitter window will undo the
		// spread — the man page says to keep accuracy the smaller of the
		// two.
		next = snapToAccuracy(next.Add(cr.jitterFor()), cr.accuracy)

		// Wait on the wall clock: a step or a new zone wakes the wait,
		// and next is reckoned again; a step past it runs the job once,
		// now, as start-on-calendar and systemd do.
		switch cr.sleepUntilWall(next, changed, booted) {
		case wallStop:
			return
		case wallBooted:
			booted = nil
			if !cr.lastRun.IsZero() {
				continue // ran meanwhile, and recorded it
			}
			t, ok := cr.readPersisted()
			if !ok {
				cr.persist(wallNow())
				continue
			}
			cr.lastRun = t
			if !cr.catchUp(wallNow()) {
				return
			}
			continue
		case wallChanged:
			continue
		}
		// The time of this run: after a step past it, next can be long
		// ago, and recorded it would be caught up at the next start.
		ran := calendarFrom(wallNow(), next)
		last := cr.lastRun
		cr.lastRun = ran
		if !cr.runOnce() {
			return
		}
		if !cr.ran {
			cr.lastRun = last
		}
		cr.persistRun(ran)
		from = calendarFrom(wallNow(), named)
	}
}

// reckonFrom is from on the clock and in the zone of now: no later than
// now (the clock was set back; under a second is the wait having ended a
// hair early, and that time must not be named again), and for a persistent job no earlier than
// its recorded run. That record is after from when the clock was behind
// at the start, on a machine without a battery-backed one; once the clock
// is set the job is not due again for a time it has run for.
func (cr *CronRunner) reckonFrom(from, now time.Time) time.Time {
	if from.After(now.Add(time.Second)) {
		from = now
	}
	if cr.persistent && cr.lastRun.After(from) && !cr.lastRun.After(now) {
		from = cr.lastRun
	}
	return from.In(now.Location())
}

// persistPath returns the on-disk path for this cron's lastRun record.
// Uses the parent service's name, sanitised so a "/" in the name can't
// escape the store directory.
func (cr *CronRunner) persistPath() string {
	return cronStampPath(cr.svc.Name())
}

// cronStampPath is where cron-persistent keeps the last run of the
// service name.
func cronStampPath(name string) string {
	return filepath.Join(cronPersistDir, strings.ReplaceAll(name, "/", "_"))
}

// readPersisted returns the parsed lastRun timestamp; the bool is false
// on any error (missing file / unreadable / unparseable), matching the
// "no previous run" case exactly.
func (cr *CronRunner) readPersisted() (time.Time, bool) {
	return cr.svc.Record().services.readNameStamp(cronStampPath, cr.svc.Name())
}

// readNameStamp reads the stamp kept for the service name, at
// pathOf(name), and the one kept under name.service, and returns the
// newer. A release before 4.19.0 ran a service started as NAME.service
// as a service of that name, and its last run is recorded there: read
// under the service's name alone, the first start after the upgrade
// found no record and the run missed meanwhile was not caught up; and
// after a downgrade and a second upgrade the record under the service's
// name is the older of the two. Only where the loader takes
// name.service for another name of name (otherStampName).
func (ss *ServiceSet) readNameStamp(pathOf func(string) string, name string) (time.Time, bool) {
	t, ok := ss.readStampSaying(pathOf(name), name)
	if other := ss.otherStampName(name); other != "" {
		if ot, ook := ss.readStampSaying(pathOf(other), name); ook && (!ok || ot.After(t)) {
			return ot, true
		}
	}
	return t, ok
}

// readStampSaying is loadStamp for the service name, with false for any
// error, which is "no previous run". One other than that there is no
// record is logged: a run missed meanwhile is not caught up.
func (ss *ServiceSet) readStampSaying(path, name string) (time.Time, bool) {
	t, err := loadStamp(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) && ss != nil && ss.logger != nil {
		ss.logger.Error("Service '%s': the record of its last run cannot be used, taken as never run: %v", name, err)
	}
	return t, err == nil
}

// writeNameStamp writes the stamp of the service name, and removes the
// one under name.service, which readNameStamp would otherwise go on
// comparing with it.
func (ss *ServiceSet) writeNameStamp(pathOf func(string) string, name string, t time.Time) error {
	path, otherPath := pathOf(name), ""
	if other := ss.otherStampName(name); other != "" {
		otherPath = pathOf(other)
	}
	if err := writeStamp(path, t); err != nil {
		return err
	}
	if otherPath != "" {
		os.Remove(otherPath)
	}
	return nil
}

// otherStampName is name.service where the loader takes that for
// another name of the service name, else "": a real description called
// name.service is another service, and the stamp of that name its own.
func (ss *ServiceSet) otherStampName(name string) string {
	if ss == nil {
		return ""
	}
	l, ok := ss.GetLoader().(interface {
		ServiceSuffixTarget(string) (string, bool)
	})
	if !ok {
		return ""
	}
	if target, ok := l.ServiceSuffixTarget(name + ".service"); !ok || target != name {
		return ""
	}
	return name + ".service"
}

// writePersisted saves the lastRun timestamp atomically (writeStamp).
// Failures are logged but don't propagate — persistence is best-effort
// by design.
func (cr *CronRunner) writePersisted(t time.Time) {
	if err := cr.svc.Record().services.writeNameStamp(cronStampPath, cr.svc.Name(), t); err != nil {
		cr.logger.Error("Service '%s': cron persist: %v", cr.svc.Name(), err)
	}
}

// maxStamp is more than the time writeStamp writes takes.
const maxStamp = 128

// readStampFile is a variable for the tests: a read that hangs, with /var.
var readStampFile = statefile.Read

// loadStamp reads a time writeStamp wrote.
func loadStamp(path string) (time.Time, error) {
	data, err := readStampFile(path, maxStamp)
	if err != nil {
		return time.Time{}, err
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(data)))
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// readStamp is loadStamp, with false for any error.
func readStamp(path string) (time.Time, bool) {
	t, err := loadStamp(path)
	return t, err == nil
}

// writeStamp saves t at path atomically and durably (statefile.Commit), so
// neither a crash nor a power cut leaves a torn or an empty file. Shared by
// cron-persistent and start-on-calendar-persistent.
func writeStamp(path string, t time.Time) error {
	defer statefile.Begin()()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("mkdir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	if _, err := fmt.Fprintln(tmp, t.Format(time.RFC3339Nano)); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return fmt.Errorf("write: %w", err)
	}
	return statefile.Commit(tmp, path)
}

// runOnce executes the cron command once. Returns false if the loop
// should exit (stop requested or on-error=stop and command failed).
func (cr *CronRunner) runOnce() bool {
	// Check stop before starting
	select {
	case <-cr.stopCh:
		return false
	default:
	}

	cr.mu.Lock()
	cr.running = true
	cr.mu.Unlock()

	cr.ran = true
	err := cr.executeCommand()
	if commandNotRun(err) {
		cr.ran = false
	}

	cr.mu.Lock()
	cr.running = false
	cr.mu.Unlock()

	if err != nil {
		cr.logger.Error("cron-command for '%s' failed: %v", cr.svc.Name(), err)
		// A command that could not be run, for want of a descriptor or
		// memory in slinit, has not failed: the next tick runs it.
		if cr.onError == "stop" && !commandNotRun(err) {
			return false
		}
	}

	return true
}

// fireContext bounds one run. An interval run may not outlive its period. A
// calendar run has no such limit: it used to get a minute, which killed a
// nightly system update part way through. A runner being stopped lets either
// finish, for up to cronStopWait.
func (cr *CronRunner) fireContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	if cr.interval > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), cr.interval)
	}
	stopCh := cr.stopCh
	crashguard.Go("service.fireContext", func() {
		select {
		case <-stopCh:
		case <-ctx.Done():
			return
		}
		select {
		case <-time.After(cronStopWait.Load()):
			cancel()
		case <-ctx.Done():
		}
	})
	return ctx, cancel
}

// executeCommand runs the cron command in a process group of its own; one it
// skips is no error, and leaves ran false. Ending
// it means SIGTERM to the group and SIGKILL after cronStopGrace: a kill of the
// direct child alone left the rest of `sh -c "a; b"` running with nobody
// watching. A command that finishes by itself may leave a daemon behind.
func (cr *CronRunner) executeCommand() error {
	if len(cr.command) == 0 {
		return nil
	}
	if cr.left.stuck() {
		cr.ran = false
		cr.logger.Error("Service '%s': cron-command skipped: %v", cr.svc.Name(), errLeftBehind)
		return nil
	}

	ctx, cancel := cr.fireContext()
	defer cancel()

	cmd := exec.CommandContext(ctx, cr.command[0], cr.command[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// The service's run-as, working directory and environment; it ran as
	// root. Setpgid stays: applyRunAs adds the credential to it.
	if err := prepareHookCmdFor(ctx, cr.svc, cmd); err != nil {
		cr.ran = false
		if ctx.Err() == nil {
			// The reason may be gone by the next tick: no failure, which
			// would end the job with cron-on-error=stop.
			cr.logger.Error("Service '%s': cron-command skipped: %v", cr.svc.Name(), err)
			return nil
		}
		// The run's time ran out waiting for the scheduling lock (held
		// longer than the interval by a start or a stop), or the runner
		// is being stopped. Neither is the command failing: this tick
		// is skipped, as a health check skips one. Reporting ctx.Err()
		// logged a failure, and with cron-on-error=stop ended the cron
		// job for good although the command never ran.
		select {
		case <-cr.stopCh:
		default:
			cr.logger.Info("Service '%s': cron-command skipped: slinit was busy for the whole run window",
				cr.svc.Name())
		}
		return nil
	}
	cmd.WaitDelay = cronStopGrace.Load()
	cmd.Cancel = func() error {
		// Called by os/exec on its own goroutine: a panic here is PID 1's.
		defer crashguard.Guard("service.cron cancel")
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		if err == syscall.ESRCH {
			return os.ErrProcessDone
		}
		return err
	}
	name := cr.svc.Name()
	out, outErr := startCronOutput(cmd, name)
	if outErr != nil {
		cr.logger.Error("Service '%s': cron output pipe: %v", name, outErr)
	}
	began := time.Now()
	// RunAdhoc, not cmd.Run: slinit's global SIGCHLD reaper can claim
	// the zombie before os/exec's own wait sees it, and the exit code
	// gates on-error=stop. RunAdhoc registers the child so the reaper
	// hands the real status back instead.
	var started atomic.Int64
	run := runCronCommand // read here: the run may outlive the wait
	err := cr.left.run(ctx, cmd.WaitDelay+hookKillGrace.Load(), func() error {
		return run(cmd, func(p int) {
			started.Store(int64(p))
			if out != nil {
				out.pid.Store(int64(p))
			}
		})
	})
	pid := int(started.Load())
	if ctx.Err() != nil && pid > 0 {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	if out != nil {
		out.finish()
	}
	stopped := false
	if ctx.Err() != nil {
		select {
		case <-cr.stopCh:
			stopped = true // ended because of the stop: not the command's failure
		default:
		}
	}
	if isECHILDErr(err) {
		// Fallback only. With RunAdhoc the status is routed back, so
		// getting here means the router had nothing either — the
		// command still ran, and a spurious error line on every cron
		// tick is the worse of the two outcomes.
		err = nil
	}
	emitCronRunResult(name, pid, time.Since(began), err, stopped)
	if stopped {
		return nil
	}
	return err
}

// cronSlot is the cron task of a service, for the types that can have one. A
// reload swaps the runner; the running one has to be stopped first, or it runs
// on with nothing left that can stop it. The replacement starts once the
// modifiers, which the loader applies last, are in.
//
// Nothing here waits for a run: these are called under the queue lock. A
// replaced runner finishes its run on its own, and cronHold waits for it.
type cronSlot struct {
	cronRunner  *CronRunner
	cronRestart bool
	replaced    <-chan struct{} // a replaced runner's loop, until it exits
}

func (c *cronSlot) setCronRunner(r *CronRunner) {
	if c.cronRunner != nil {
		if c.cronRunner.active() {
			c.cronRestart = true
		}
		c.replaced = c.cronRunner.signalStop()
	}
	c.cronRunner = r
}

// stopCron tells the task to stop, without waiting for a run under way.
func (c *cronSlot) stopCron() {
	if c.cronRunner != nil {
		c.cronRunner.signalStop()
	}
}

// cronHold stops the task and returns a channel closed once no run of it is
// under way, or nil when none is. Stopped uses it to keep the service in
// STOPPING until then without holding the queue lock: a shutdown still lets a
// nightly update finish, and nothing else waits for it.
func (c *cronSlot) cronHold() <-chan struct{} {
	var pending []<-chan struct{}
	for _, ch := range []<-chan struct{}{c.replaced, c.cronRunnerDone()} {
		if ch == nil {
			continue
		}
		select {
		case <-ch:
		default:
			pending = append(pending, ch)
		}
	}
	if len(pending) == 0 {
		c.replaced = nil
		return nil
	}
	if len(pending) == 1 {
		return pending[0]
	}
	all := make(chan struct{})
	crashguard.Go("service.cronHold", func() {
		for _, ch := range pending {
			<-ch
		}
		close(all)
	})
	return all
}

func (c *cronSlot) cronRunnerDone() <-chan struct{} {
	if c.cronRunner == nil {
		return nil
	}
	return c.cronRunner.signalStop()
}

// SetCronModifiers applies the scheduling modifiers to whichever cron runner
// was configured. One entry point for both modes on purpose: the modifiers used
// to be applied per mode, and interval mode simply never received jitter or
// persistence, so two of the three directives did nothing when combined with
// cron-interval.
func (c *cronSlot) SetCronModifiers(
	randomizedDelay time.Duration, fixedRandom, persistent bool, accuracy time.Duration,
) {
	if c.cronRunner == nil {
		return
	}
	c.cronRunner.SetRandomizedDelay(randomizedDelay, fixedRandom)
	c.cronRunner.SetPersistent(persistent)
	c.cronRunner.SetAccuracy(accuracy)
	if c.cronRestart {
		c.cronRestart = false
		c.cronRunner.Start()
	}
}

// ClearCron removes the task, as a reload of a file without one does.
func (c *cronSlot) ClearCron() {
	if c.cronRunner != nil {
		c.replaced = c.cronRunner.signalStop()
	}
	c.cronRunner = nil
	c.cronRestart = false
}

// isECHILDErr reports whether err is a waitid/wait4 ECHILD wrapped
// in any of the shapes Go's os/exec surfaces (bare syscall.Errno,
// *os.SyscallError). Extracted so cron_test.go can assert the same
// predicate the runtime uses.
func isECHILDErr(err error) bool {
	return err != nil && errors.Is(err, syscall.ECHILD)
}
