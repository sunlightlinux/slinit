package service

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/pkg/process"
)

// Wall-clock steps and time zone changes.
//
// A calendar timer is a Go timer, which counts on the monotonic clock:
// armed for 03:00 at 01:00, it fires two hours later whatever the wall
// clock did meanwhile. When the wall clock is stepped (settimeofday,
// an NTP step at boot on a machine without an RTC, timedated's
// SetTime) or the time zone changes (/etc/localtime replaced), that is
// no longer 03:00, and a start-on-calendar job ran at the wrong time,
// or a day late. systemd recomputes its calendar timers on both
// events (src/core/manager.c, timer.c); ClockWatcher is that for
// slinit: one watcher for the process, not one per timer, telling its
// subscribers (CalendarStarter.ClockChanged) to recompute.
//
// A step is seen through a timerfd on CLOCK_REALTIME armed with
// TFD_TIMER_ABSTIME|TFD_TIMER_CANCEL_ON_SET for the far future: its
// read fails with ECANCELED whenever the clock is set, by however
// little. A slew (adjtime, NTP's ordinary corrections) sets nothing
// and is not reported. A zone change is seen through inotify on the
// directory of /etc/localtime, filtered by its name, which catches a
// rename over it (timedated, slinit-timedatectl), ln -sf, and a write
// in place.
//
// Go reads the zone of time.Local once, and cannot be told to read it
// again without racing every goroutine that formats a time. So the
// zone is loaded here, from /etc/localtime, and handed to subscribers,
// which reckon in it (time.Now().In(zone)); time.Local, and what the
// rest of slinit formats with it, keeps the zone slinit started with.
// With TZ set in slinit's environment Go uses TZ, not /etc/localtime,
// and so does the watcher: it then watches for steps only.

// clockStepSource reports wall-clock steps. Wait blocks until the clock
// is set (stepped true) or the source is closed (false, nil).
type clockStepSource interface {
	Wait() (stepped bool, err error)
	Close() error
}

// zoneChangeSource reports that the time zone file may have changed.
// Wait blocks until it may have (true) or the source is closed (false,
// nil).
type zoneChangeSource interface {
	Wait() (changed bool, err error)
	Close() error
}

// ClockEvent is what a ClockWatcher saw.
type ClockEvent int

const (
	ClockStepped     ClockEvent = iota // the wall clock was set
	ClockZoneChanged                   // the time zone changed
)

// ClockWatcher tells its subscribers when the wall clock was stepped or
// the time zone changed. Its methods are safe for concurrent use.
type ClockWatcher struct {
	logger   ServiceLogger
	steps    clockStepSource  // nil: steps are not watched
	zones    zoneChangeSource // nil: the zone is not watched
	loadZone func() (*time.Location, []byte, error)

	mu       sync.Mutex // serializes dispatch, and guards what follows
	subs     []func(zone *time.Location, ev ClockEvent)
	zone     *time.Location
	zoneData []byte // the zone file as last read, to tell a real change
	closed   bool

	// zoneMu keeps two reads of the zone file, the watcher's and a
	// retry's, from taking effect in the other order. Taken before mu.
	zoneMu    sync.Mutex
	zoneRetry bool // one is armed

	wg sync.WaitGroup
}

// LocaltimePath is the time zone file the watcher follows.
const localtimePath = "/etc/localtime"

// NewClockWatcher opens the timerfd and the inotify watch. One that
// cannot be had is logged and left out: the other still works, and
// without either the watcher does nothing, as slinit did before it.
func NewClockWatcher(logger ServiceLogger) *ClockWatcher {
	var steps clockStepSource
	if s, err := newTimerfdSteps(); err != nil {
		logger.Error("Calendar timers will not follow wall-clock steps: %v", err)
	} else {
		steps = s
	}
	var zones zoneChangeSource
	if _, tzSet := os.LookupEnv("TZ"); !tzSet {
		if z, err := newLocaltimeWatch(localtimePath); err != nil {
			logger.Error("Calendar timers will not follow time zone changes: %v", err)
		} else {
			zones = z
		}
	}
	return newClockWatcher(logger, steps, zones, func() (*time.Location, []byte, error) {
		return loadLocaltime(localtimePath)
	})
}

func newClockWatcher(logger ServiceLogger, steps clockStepSource, zones zoneChangeSource,
	loadZone func() (*time.Location, []byte, error)) *ClockWatcher {
	w := &ClockWatcher{logger: logger, steps: steps, zones: zones, loadZone: loadZone, zone: time.Local}
	if zones != nil {
		// The zone file as it is now, to compare a change against; the
		// zone itself stays time.Local's until one is seen, so that
		// nothing moves at start.
		if _, data, err := loadZone(); err == nil {
			w.zoneData = data
		}
	}
	return w
}

// Subscribe adds fn, called after each step or zone change with the
// zone to reckon in. Calls are serialized; fn must not call back into
// the watcher.
func (w *ClockWatcher) Subscribe(fn func(zone *time.Location)) {
	w.SubscribeEvents(func(zone *time.Location, _ ClockEvent) { fn(zone) })
}

// SubscribeEvents is Subscribe for a subscriber that tells a step from
// a zone change (CalendarStarter.ClockEvent).
func (w *ClockWatcher) SubscribeEvents(fn func(zone *time.Location, ev ClockEvent)) {
	w.mu.Lock()
	w.subs = append(w.subs, fn)
	w.mu.Unlock()
}

// Run starts watching, in goroutines of its own; Close stops them.
func (w *ClockWatcher) Run() {
	if w.steps != nil {
		w.wg.Add(1)
		crashguard.Go("service.Run", func() {
			defer w.wg.Done()
			for {
				stepped, err := w.steps.Wait()
				if err != nil {
					w.logger.Error("Calendar timers no longer follow wall-clock steps: %v", err)
					return
				}
				if !stepped {
					return
				}
				w.logger.Info("Wall clock was set; calendar timers re-armed")
				w.dispatch(nil, ClockStepped)
			}
		})
	}
	if w.zones != nil {
		w.wg.Add(1)
		crashguard.Go("service.Run", func() {
			defer w.wg.Done()
			for {
				changed, err := w.zones.Wait()
				if err != nil {
					w.logger.Error("Calendar timers no longer follow time zone changes: %v", err)
					return
				}
				if !changed {
					return
				}
				w.zoneChanged()
			}
		})
	}
}

// zoneRetryDelay is the wait before a zone file that could not be read for
// a shortage is read again.
var zoneRetryDelay = time.Second

// zoneChanged reads the zone file again and dispatches when it holds
// another zone. A missing or unreadable one is a replacement in
// progress (ln -sf removes, then creates): the zone is kept until the
// new file is there, rather than reckon in UTC meanwhile. One slinit has
// no descriptor or memory to read gives no further event: it is read again
// in a while.
func (w *ClockWatcher) zoneChanged() {
	w.zoneMu.Lock()
	defer w.zoneMu.Unlock()
	loc, data, err := w.loadZone()
	if err != nil {
		if process.IsShortage(err) && !w.zoneRetry {
			w.zoneRetry = true
			crashguard.AfterFunc("service.zoneChanged timer", zoneRetryDelay, func() {
				w.zoneMu.Lock()
				w.zoneRetry = false
				w.zoneMu.Unlock()
				w.mu.Lock()
				closed := w.closed
				w.mu.Unlock()
				if !closed {
					w.zoneChanged()
				}
			})
		}
		return
	}
	w.mu.Lock()
	same := bytes.Equal(data, w.zoneData)
	w.zoneData = data
	w.mu.Unlock()
	if same {
		return
	}
	w.logger.Info("Time zone changed; calendar timers re-armed")
	w.dispatch(loc, ClockZoneChanged)
}

// dispatch tells every subscriber; zone is the new zone, or nil for a
// step, which keeps the current one.
func (w *ClockWatcher) dispatch(zone *time.Location, ev ClockEvent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if zone != nil {
		w.zone = zone
	}
	for _, fn := range w.subs {
		fn(w.zone, ev)
	}
}

// Close stops watching and waits for the goroutines.
func (w *ClockWatcher) Close() {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	if w.steps != nil {
		w.steps.Close()
	}
	if w.zones != nil {
		w.zones.Close()
	}
	w.wg.Wait()
}

// loadLocaltime reads the zone file at path, as Go reads time.Local's.
func loadLocaltime(path string) (*time.Location, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	loc, err := time.LoadLocationFromTZData("Local", data)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return loc, data, nil
}

// timerfdSteps is a clockStepSource on a CANCEL_ON_SET timerfd. The
// fd is non-blocking, so the os.File reads it through the runtime's
// poller and Close wakes a blocked Wait; the os.File is its only owner.
type timerfdSteps struct{ f *os.File }

func newTimerfdSteps() (*timerfdSteps, error) {
	fd, err := unix.TimerfdCreate(unix.CLOCK_REALTIME, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("timerfd_create: %w", err)
	}
	s := &timerfdSteps{f: os.NewFile(uintptr(fd), "timerfd-realtime")}
	if err := s.arm(); err != nil {
		s.f.Close()
		return nil, err
	}
	return s, nil
}

// farFuture is the absolute expiry the timerfd is armed for: never, in
// practice; only the cancellation is wanted. The largest time_t the
// kernel takes, as systemd's; on a 32-bit time_t, 2038.
func farFuture() unix.Timespec {
	ts := unix.NsecToTimespec(math.MaxInt64)
	if int64(ts.Sec) != math.MaxInt64/int64(time.Second) {
		ts = unix.Timespec{Sec: math.MaxInt32}
	}
	return ts
}

// arm (re)arms the timer; a cancellation disarms it.
func (s *timerfdSteps) arm() error {
	rc, err := s.f.SyscallConn()
	if err != nil {
		return err
	}
	var serr error
	err = rc.Control(func(fd uintptr) {
		its := unix.ItimerSpec{Value: farFuture()}
		serr = unix.TimerfdSettime(int(fd), unix.TFD_TIMER_ABSTIME|unix.TFD_TIMER_CANCEL_ON_SET, &its, nil)
		if serr != nil && its.Value.Sec != math.MaxInt32 {
			// A 64-bit time_t the kernel does not take in full
			// (systemd #14362).
			its.Value = unix.Timespec{Sec: math.MaxInt32}
			serr = unix.TimerfdSettime(int(fd), unix.TFD_TIMER_ABSTIME|unix.TFD_TIMER_CANCEL_ON_SET, &its, nil)
		}
	})
	if err != nil {
		return err
	}
	if serr != nil {
		return fmt.Errorf("timerfd_settime: %w", serr)
	}
	return nil
}

func (s *timerfdSteps) Wait() (bool, error) {
	var b [8]byte
	_, err := s.f.Read(b[:])
	return timerfdResult(err, s.arm)
}

// timerfdResult reads what a read of the timerfd returned: ECANCELED is
// a step, after which the timer is armed again before it is reported,
// so a step that comes meanwhile is not lost (the subscriber reads the
// clock after); a closed file is the end. An expiry is an error: the
// far future came, and arming for it again would expire at once.
func timerfdResult(err error, rearm func() error) (bool, error) {
	switch {
	case err == nil:
		return false, errors.New("timerfd expired: the clock is past the far future it was armed for")
	case errors.Is(err, unix.ECANCELED):
		if err := rearm(); err != nil {
			return false, err
		}
		return true, nil
	case errors.Is(err, os.ErrClosed):
		return false, nil
	}
	return false, err
}

func (s *timerfdSteps) Close() error { return s.f.Close() }

// localtimeWatch is a zoneChangeSource: inotify on the directory of the
// zone file, for its name. The directory, since the file is replaced
// rather than written (a watch on its inode would die with it), and it
// may not exist for a while.
type localtimeWatch struct {
	f    *os.File
	base string
}

func newLocaltimeWatch(path string) (*localtimeWatch, error) {
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("inotify_init1: %w", err)
	}
	dir := filepath.Dir(path)
	if _, err := unix.InotifyAddWatch(fd, dir, unix.IN_CREATE|unix.IN_MOVED_TO|unix.IN_CLOSE_WRITE|
		unix.IN_ATTRIB|unix.IN_DELETE|unix.IN_MOVED_FROM|unix.IN_ONLYDIR); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("inotify_add_watch %s: %w", dir, err)
	}
	return &localtimeWatch{f: os.NewFile(uintptr(fd), "inotify-localtime"), base: filepath.Base(path)}, nil
}

func (l *localtimeWatch) Wait() (bool, error) {
	var buf [4096]byte
	for {
		n, err := l.f.Read(buf[:])
		if errors.Is(err, os.ErrClosed) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if inotifyNames(buf[:n], l.base) {
			return true, nil
		}
	}
}

// inotifyNames reports whether the events in buf name base, or the
// queue overflowed (anything may have happened).
func inotifyNames(buf []byte, base string) bool {
	for off := 0; off+unix.SizeofInotifyEvent <= len(buf); {
		// struct inotify_event: wd, mask, cookie, len, then the name.
		mask := binary.NativeEndian.Uint32(buf[off+4:])
		nameLen := binary.NativeEndian.Uint32(buf[off+12:])
		end := off + unix.SizeofInotifyEvent + int(nameLen)
		if end > len(buf) {
			break
		}
		if mask&unix.IN_Q_OVERFLOW != 0 {
			return true
		}
		name := string(bytes.TrimRight(buf[off+unix.SizeofInotifyEvent:end], "\x00"))
		if name == base {
			return true
		}
		off = end
	}
	return false
}

func (l *localtimeWatch) Close() error { return l.f.Close() }

// wallClock tells the cron-calendar loops of a wall-clock step or zone
// change. CalendarStarter is told by the ClockWatcher directly; a cron
// loop is a goroutine waiting on a timer, so it needs something it can
// select on: a channel closed at each change and replaced. Subscribe
// WallClockChanged to the ClockWatcher.
var wallClock = struct {
	sync.Mutex
	ch   chan struct{}
	zone *time.Location // nil: time.Local
}{ch: make(chan struct{})}

// WallClockChanged records a step (zone nil) or a new zone and wakes
// every cron-calendar loop waiting for its next time.
func WallClockChanged(zone *time.Location) {
	wallClock.Lock()
	defer wallClock.Unlock()
	if zone != nil {
		wallClock.zone = zone
	}
	close(wallClock.ch)
	wallClock.ch = make(chan struct{})
}

// wallClockChange returns a channel closed at the next change.
func wallClockChange() <-chan struct{} {
	wallClock.Lock()
	defer wallClock.Unlock()
	return wallClock.ch
}

// wallNow is the time in the zone the ClockWatcher last reported, or in
// time.Local before it reported one.
func wallNow() time.Time {
	wallClock.Lock()
	zone := wallClock.zone
	wallClock.Unlock()
	if zone == nil {
		return time.Now()
	}
	return time.Now().In(zone)
}
