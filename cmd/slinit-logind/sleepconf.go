package main

import (
	"fmt"
	"os"
	"strconv"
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
//   - suspend-then-hibernate suspends with the RTC alarm set to
//     HibernateDelaySec, and if it is the alarm that woke the machine,
//     hibernates. A user who wakes it first just has it back.

type sleepConfig struct {
	AllowSuspend              bool
	AllowHibernation          bool
	AllowHybridSleep          *bool // nil: AllowSuspend && AllowHibernation, as systemd
	AllowSuspendThenHibernate *bool
	SuspendState              []string
	HibernateDelay            time.Duration
	Warnings                  []string
}

// defaultHibernateDelay is systemd's for a machine whose battery it
// cannot estimate.
const defaultHibernateDelay = 2 * time.Hour

func defaultSleepConfig() sleepConfig {
	return sleepConfig{
		AllowSuspend: true, AllowHibernation: true,
		SuspendState:   []string{"mem", "standby", "freeze"},
		HibernateDelay: defaultHibernateDelay,
	}
}

// sleepConfigPaths are read like buttonConfigPaths: the first present.
var sleepConfigPaths = []string{"/etc/slinit/sleep.conf", "/etc/elogind/sleep.conf"}

func loadSleepConfig() sleepConfig {
	c := defaultSleepConfig()
	for _, p := range sleepConfigPaths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		c.parse(string(b), p)
		break
	}
	return c
}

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
		}
	}
	c.Warnings = append(c.Warnings, bc.Warnings...)
}

func (c sleepConfig) allowHybrid() bool {
	if c.AllowHybridSleep != nil {
		return *c.AllowHybridSleep
	}
	return c.AllowSuspend && c.AllowHibernation
}

func (c sleepConfig) allowSTH() bool {
	if c.AllowSuspendThenHibernate != nil {
		return *c.AllowSuspendThenHibernate
	}
	return c.AllowSuspend && c.AllowHibernation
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

// rtcWakeAlarmPath and powerDiskPath are sysfs; bootNow is the clock
// that keeps counting through a suspend. Variables for the tests.
var (
	rtcWakeAlarmPath = "/sys/class/rtc/rtc0/wakealarm"
	powerDiskPath    = "/sys/power/disk"
	powerStatePath   = "/sys/power/state"
	bootNow          = func() time.Duration {
		var ts unix.Timespec
		_ = unix.ClockGettime(unix.CLOCK_BOOTTIME, &ts)
		return time.Duration(ts.Nano())
	}
)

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
	if _, err := os.Stat(rtcWakeAlarmPath); err != nil {
		return "na"
	}
	return "yes"
}

// suspendThenHibernate is the sleep itself, run inside the handshake.
// The alarm is cleared first (one already armed makes the write fail
// with EBUSY) and after; whether the alarm is what woke the machine is
// read off CLOCK_BOOTTIME, which counts the time suspended.
func (m *manager) suspendThenHibernate(state string, delay time.Duration) *dbus.Error {
	secs := int64(delay / time.Second)
	if secs < 1 {
		secs = 1
	}
	_ = os.WriteFile(rtcWakeAlarmPath, []byte("0"), 0)
	if err := os.WriteFile(rtcWakeAlarmPath, []byte("+"+strconv.FormatInt(secs, 10)), 0); err != nil {
		return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
			[]any{fmt.Sprintf("Cannot set the RTC alarm to come back and hibernate: %v", err)})
	}
	start := bootNow()
	err := suspendViaInit(state)
	_ = os.WriteFile(rtcWakeAlarmPath, []byte("0"), 0)
	if err != nil {
		return err
	}
	// A little slack: the alarm can fire a moment early by the kernel's
	// clock, and nobody wakes a laptop by hand in the last few seconds.
	if bootNow()-start < time.Duration(secs)*time.Second-5*time.Second {
		return nil // woken by the user before the delay: stay up
	}
	fmt.Fprintf(os.Stderr, "slinit-logind: suspended for %s, hibernating\n", time.Duration(secs)*time.Second)
	return suspendViaInit("disk")
}

// sleepConf is sleep.conf as read, or the defaults.
func (m *manager) sleepConf() sleepConfig {
	if m.sleepCfg == nil {
		return defaultSleepConfig()
	}
	return *m.sleepCfg
}

// suspendVerb is the verb for a plain suspend: SuspendState='s pick.
func (m *manager) suspendVerb(method string) sleepVerb {
	return sleepVerb{method, m.sleepConf().suspendState()}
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
