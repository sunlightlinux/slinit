package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// sleep.conf, and the two sleeps that are more than one kernel write.
//
// elogind and systemd read a sleep.conf saying which sleeps a machine
// allows (AllowSuspend=, AllowHibernation=, ...), which suspend state to
// use, and how long suspend-then-hibernate stays suspended. None of it
// was read, so a machine whose hibernation is broken could not take it
// off the menu. HybridSleep and SuspendThenHibernate were aliases for a
// single state; they now do what their names say:
//
//   - hybrid sleep asks PID 1 for its "hybrid" state, which writes the
//     image and then suspends to RAM (pkg/shutdown);
//   - suspend-then-hibernate suspends with a wake alarm at
//     HibernateDelaySec, and if it is the alarm that woke the machine,
//     hibernates. A user who wakes it first just has it back.

type sleepConfig struct {
	AllowSuspend              bool
	AllowHibernation          bool
	AllowHybridSleep          *bool // nil: AllowSuspend && AllowHibernation, as systemd
	AllowSuspendThenHibernate *bool
	SuspendState              []string
	HibernateDelay            time.Duration
	// MemorySleepMode and HibernateMode are written to
	// /sys/power/mem_sleep and /sys/power/disk before the sleep that
	// uses them, the first the kernel takes; empty leaves the kernel's
	// choice alone. HibernateOnACPower=no keeps suspend-then-hibernate
	// suspended while on AC.
	MemorySleepMode    []string
	HibernateMode      []string
	HibernateOnACPower bool
	Sources            []string // the files read, in order (debug log)
	Warnings           []string
}

// defaultHibernateDelay is systemd's for a machine whose battery it
// cannot estimate.
const defaultHibernateDelay = 2 * time.Hour

func defaultSleepConfig() sleepConfig {
	return sleepConfig{
		AllowSuspend: true, AllowHibernation: true,
		SuspendState:       []string{"mem", "standby", "freeze"},
		HibernateDelay:     defaultHibernateDelay,
		HibernateOnACPower: true,
	}
}

// loadSleepConfig reads sleep.conf and its drop-ins, as logind.conf
// (confdirs.go).
func loadSleepConfig() sleepConfig {
	c := defaultSleepConfig()
	files, warnings := readConfFiles(confLayoutFor("sleep.conf"))
	c.Warnings = append(c.Warnings, warnings...)
	for _, f := range files {
		c.parse(f.Data, f.Path)
	}
	c.Sources = confPaths(files)
	return c
}

// parse reads the [Sleep] section of one file; each later file
// overrides the keys it sets.
func (c *sleepConfig) parse(text, path string) {
	var bc buttonConfig // for its value readers and warnings
	inSleep := false
	for n, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || line[0] == '#' || line[0] == ';' {
			continue
		}
		if line[0] == '[' {
			inSleep = strings.EqualFold(line, "[Sleep]")
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !inSleep || !ok {
			continue
		}
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		where := fmt.Sprintf("%s:%d", path, n+1)
		switch key {
		case "AllowSuspend":
			c.AllowSuspend = bc.boolean(value, key, where, c.AllowSuspend)
		case "AllowHibernation":
			c.AllowHibernation = bc.boolean(value, key, where, c.AllowHibernation)
		case "AllowHybridSleep":
			v := bc.boolean(value, key, where, true)
			c.AllowHybridSleep = &v
		case "AllowSuspendThenHibernate":
			v := bc.boolean(value, key, where, true)
			c.AllowSuspendThenHibernate = &v
		case "SuspendState":
			if f := strings.Fields(value); len(f) > 0 {
				c.SuspendState = f
			}
		case "HibernateDelaySec":
			c.HibernateDelay = bc.seconds(value, key, where, c.HibernateDelay)
		case "MemorySleepMode":
			c.MemorySleepMode = strings.Fields(value)
		case "HibernateMode":
			c.HibernateMode = strings.Fields(value)
		case "HibernateOnACPower":
			c.HibernateOnACPower = bc.boolean(value, key, where, c.HibernateOnACPower)
		}
	}
	c.Warnings = append(c.Warnings, bc.Warnings...)
}

// allowHybrid and allowSTH: the key when set, else yes — and in either
// case only with both suspend and hibernation allowed, as systemd's
// sleep_supported checks the operations they are made of.
func (c sleepConfig) allowHybrid() bool {
	return (c.AllowHybridSleep == nil || *c.AllowHybridSleep) && c.AllowSuspend && c.AllowHibernation
}

func (c sleepConfig) allowSTH() bool {
	return (c.AllowSuspendThenHibernate == nil || *c.AllowSuspendThenHibernate) && c.AllowSuspend && c.AllowHibernation
}

// suspendState is the first SuspendState= the kernel offers, as in
// systemd; "mem" when it offers none of them, so the error names it.
func (c sleepConfig) suspendState() string {
	for _, s := range c.SuspendState {
		if canSleep(s) == "yes" {
			return s
		}
	}
	return "mem"
}

// powerDiskPath and powerStatePath are sysfs. Variables for the tests.
var (
	powerDiskPath  = "/sys/power/disk"
	powerStatePath = "/sys/power/state"
)

// armWakeAlarm arms a CLOCK_BOOTTIME_ALARM timer for d, as systemd's
// suspend-then-hibernate does: the kernel programs the RTC to wake the
// machine when it expires, alongside any other wake alarm rather than
// over it (writing rtc0/wakealarm would cancel an rtcwake someone set),
// and drops it if this daemon dies. fired reports whether it expired;
// release closes it. A variable for the tests.
var armWakeAlarm = func(d time.Duration) (fired func() bool, release func(), err error) {
	fd, err := unix.TimerfdCreate(unix.CLOCK_BOOTTIME_ALARM, unix.TFD_NONBLOCK|unix.TFD_CLOEXEC)
	if err != nil {
		return nil, nil, err
	}
	its := unix.ItimerSpec{Value: unix.NsecToTimespec(d.Nanoseconds())}
	if err := unix.TimerfdSettime(fd, 0, &its, nil); err != nil {
		unix.Close(fd)
		return nil, nil, err
	}
	fired = func() bool {
		var buf [8]byte
		n, err := unix.Read(fd, buf[:])
		return err == nil && n == 8
	}
	return fired, func() { unix.Close(fd) }, nil
}

// wakeAlarmSupported probes for an RTC that can wake the machine, as
// systemd's clock_supported(CLOCK_BOOTTIME_ALARM) does: clock_gettime on
// the clock fails with EINVAL where the kernel has no alarm-capable RTC,
// while creating a timer on it would succeed (it needs only
// CAP_WAKE_ALARM) and then wake nothing — a suspend-then-hibernate that
// suspends for good.
var wakeAlarmSupported = func() bool {
	var ts unix.Timespec
	return unix.ClockGettime(unix.CLOCK_BOOTTIME_ALARM, &ts) == nil
}

// canHybrid: hibernation, and a "suspend" hibernation mode to use.
func canHybrid() string {
	if canSleep("disk") != "yes" {
		return "na"
	}
	b, err := os.ReadFile(powerDiskPath)
	if err != nil {
		return "na"
	}
	for _, tok := range strings.Fields(string(b)) {
		if strings.Trim(tok, "[]") == "suspend" {
			return "yes"
		}
	}
	return "na"
}

// sthState is the sleepVerb state of suspend-then-hibernate: not a
// kernel token, the handshake runs suspendThenHibernate for it.
const sthState = "suspend-then-hibernate"

// canSuspendThenHibernate: a suspend state, hibernation, and an RTC to
// come back with.
func canSuspendThenHibernate() string {
	if canSleep("disk") != "yes" {
		return "na"
	}
	if canSleep("mem") != "yes" && canSleep("freeze") != "yes" && canSleep("standby") != "yes" {
		return "na"
	}
	if !wakeAlarmSupported() {
		return "na"
	}
	return "yes"
}

// suspendThenHibernate is the sleep itself, run inside the handshake:
// suspend with a wake alarm at delay, and hibernate if the alarm is what
// ended the suspend. A user who woke the machine first just has it back.
//
// With HibernateOnACPower=no, an alarm that finds the machine on AC puts
// it back to sleep for another delay instead of hibernating, so the
// countdown only ends on battery, as systemd's does.
func (m *manager) suspendThenHibernate(state string, delay time.Duration) *dbus.Error {
	delay = max(delay, time.Second)
	cfg := m.sleepConf()
	for {
		fired, release, err := armWakeAlarm(delay)
		if err != nil {
			return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
				[]any{fmt.Sprintf("Cannot set a wake alarm to come back and hibernate: %v", err)})
		}
		serr := suspendViaInit(state)
		woke := fired()
		release()
		if serr != nil {
			return serr
		}
		if !woke {
			return nil // woken before the delay: stay up
		}
		if !cfg.HibernateOnACPower && acPower() {
			fmt.Fprintf(os.Stderr, "slinit-logind: on AC power, staying suspended (HibernateOnACPower=no)\n")
			if err := writeSleepMode(memSleepPath, cfg.MemorySleepMode); err != nil {
				return err
			}
			continue
		}
		break
	}
	fmt.Fprintf(os.Stderr, "slinit-logind: suspended for %s, hibernating\n", delay)
	if err := writeSleepMode(powerDiskPath, cfg.HibernateMode); err != nil {
		return err
	}
	return suspendViaInit("disk")
}

// acPower is onExternalPower, a variable for the tests.
var acPower = onExternalPower

// memSleepPath picks the suspend variant (s2idle, shallow, deep). A
// variable for the tests.
var memSleepPath = "/sys/power/mem_sleep"

// writeSleepMode writes the first of modes the kernel takes to path, as
// systemd's write_mode does: none taken fails the sleep rather than
// sleeping in a mode nobody asked for. No modes leaves it alone.
func writeSleepMode(path string, modes []string) *dbus.Error {
	if len(modes) == 0 {
		return nil
	}
	var last error
	for _, mode := range modes {
		if last = os.WriteFile(path, []byte(mode), 0); last == nil {
			return nil
		}
	}
	return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
		[]any{fmt.Sprintf("Cannot write %s to %s: %v", strings.Join(modes, " or "), path, last)})
}

// prepareSleepModes writes the modes the sleep about to run uses: the
// memory sleep mode for a suspend (and a hybrid sleep, which ends in
// one), the hibernation mode for a hibernation. A hybrid sleep's disk
// mode is PID 1's to set.
func (m *manager) prepareSleepModes(state string) *dbus.Error {
	cfg := m.sleepConf()
	switch state {
	case "mem", "hybrid", sthState:
		return writeSleepMode(memSleepPath, cfg.MemorySleepMode)
	case "disk":
		return writeSleepMode(powerDiskPath, cfg.HibernateMode)
	}
	return nil
}

// sleepConf is sleep.conf as read, or the defaults.
func (m *manager) sleepConf() sleepConfig {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	if m.sleepCfg == nil {
		return defaultSleepConfig()
	}
	return *m.sleepCfg
}

// suspendVerb is the verb for a plain suspend: SuspendState='s pick.
func (m *manager) suspendVerb(method string) sleepVerb {
	return sleepVerb{method: method, state: m.sleepConf().suspendState()}
}

// sleepAllowed is sleep.conf's say over each method.
func (c sleepConfig) sleepAllowed(method string) bool {
	switch method {
	case "Hibernate":
		return c.AllowHibernation
	case "HybridSleep":
		return c.allowHybrid()
	case "SuspendThenHibernate":
		return c.allowSTH()
	}
	return c.AllowSuspend // Suspend, Sleep
}

// sleepCapability is the Can* probe for a method: "na" when sleep.conf
// disallows it, else what the kernel offers.
func (m *manager) sleepCapability(method string) string {
	if !m.sleepConf().sleepAllowed(method) {
		return "na"
	}
	switch method {
	case "Hibernate":
		return probeSleep("disk")
	case "HybridSleep":
		return probeSleep("hybrid")
	case "SuspendThenHibernate":
		return probeSleep(sthState)
	}
	return probeSleep(m.sleepConf().suspendState())
}
