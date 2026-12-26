package service

import (
	"time"

	"golang.org/x/sys/unix"
)

// start-on-calendar-wake, a .timer's WakeSystem=yes: the machine is woken
// from suspend for the service's calendar time.
//
// The timers themselves stay what they are. Beside them one timerfd on
// CLOCK_REALTIME_ALARM is set to the first time any such service is due at.
// Nobody reads it: that it is set is what has the kernel program the RTC
// when the machine is suspended (alarmtimer_suspend). On the resume the
// kernel cancels the ClockWatcher's timer, and ClockChanged starts what is
// due by then, as it does after any other resume.

// wakeAlarm is the timerfd; its methods are called with CalendarStarter.mu
// held.
type wakeAlarm struct {
	fd     int // -1 for none
	at     time.Time
	failed bool // said that there is no alarm to be had
}

// setWakeAlarm sets the alarm fd, opened when it is -1, and returns it. A
// zero time takes the alarm off. A var for tests.
var setWakeAlarm = func(fd int, at time.Time) (int, error) {
	if fd < 0 {
		var err error
		if fd, err = unix.TimerfdCreate(unix.CLOCK_REALTIME_ALARM, unix.TFD_CLOEXEC|unix.TFD_NONBLOCK); err != nil {
			return -1, err
		}
	}
	var spec unix.ItimerSpec
	if !at.IsZero() {
		spec.Value = unix.NsecToTimespec(at.UnixNano())
	}
	return fd, unix.TimerfdSettime(fd, unix.TFD_TIMER_ABSTIME, &spec, nil)
}

// wakeLocked sets the alarm to the first time a service with
// start-on-calendar-wake is due. Without one there is no alarm, and without
// CAP_WAKE_ALARM or a clock that can wake the machine the service runs once
// it is awake, as systemd's timers then do.
func (c *CalendarStarter) wakeLocked() {
	var first time.Time
	for name, tm := range c.timings {
		if tm.wake && c.timers[name] != nil && !tm.due.IsZero() && (first.IsZero() || tm.due.Before(first)) {
			first = tm.due
		}
	}
	if first.Equal(c.wake.at) || first.IsZero() && c.wake.fd < 0 {
		return
	}
	fd, err := setWakeAlarm(c.wake.fd, first)
	c.wake.fd, c.wake.at = fd, first
	if err != nil {
		c.wake.at = time.Time{}
		if !c.wake.failed {
			c.wake.failed = true
			c.logger.Error("start-on-calendar-wake: the machine cannot be woken from suspend (%v); services run when it is awake", err)
		}
	}
}
