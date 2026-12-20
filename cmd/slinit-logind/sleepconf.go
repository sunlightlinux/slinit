package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/control"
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
	// SuspendState is systemd's list (config_parse_strv): a repeated key
	// adds to it, an empty one resets it to the default (nil, which
	// finish fills in, dropping "disk").
	SuspendState    []string
	suspendStateSet bool // a file set it: its list replaces the default
	HibernateDelay  time.Duration
	// MemorySleepMode and HibernateMode are written to
	// /sys/power/mem_sleep and /sys/power/disk before the sleep that
	// uses them, the first the kernel takes; empty leaves the kernel's
	// choice alone. HibernateMode defaults to systemd's "platform
	// shutdown". HibernateOnACPower=no keeps suspend-then-hibernate
	// suspended while on AC.
	MemorySleepMode    []string
	HibernateMode      []string
	HibernateOnACPower bool
	// SuspendEstimation is read and kept for the record: nothing here
	// estimates the battery (see finish).
	SuspendEstimation time.Duration
	// SuspendByUsing and HibernateByUsing are elogind's: programs PID 1
	// runs in turn instead of the kernel write for a suspend, and for a
	// hibernation or hybrid sleep, until one exits 0 (using).
	SuspendByUsing   []string
	HibernateByUsing []string
	// HandleNvidiaSleep is elogind's: tell the NVIDIA driver about each
	// sleep (nvidiasleep.go).
	HandleNvidiaSleep bool
	Sources           []string // the files read, in order (debug log)
	Warnings          []string
}

// defaultHibernateDelay is systemd's for a machine whose battery it
// cannot estimate.
const defaultHibernateDelay = 2 * time.Hour

// defaultSuspendEstimation is systemd's DEFAULT_SUSPEND_ESTIMATION_USEC.
const defaultSuspendEstimation = time.Hour

// defaultSuspendState and defaultHibernateMode are systemd's
// sleep_default_state_table and sleep_default_mode_table entries.
var (
	defaultSuspendState  = []string{"mem", "standby", "freeze"}
	defaultHibernateMode = []string{"platform", "shutdown"}
)

func defaultSleepConfig() sleepConfig {
	return sleepConfig{
		AllowSuspend: true, AllowHibernation: true,
		SuspendState:       append([]string(nil), defaultSuspendState...),
		HibernateMode:      append([]string(nil), defaultHibernateMode...),
		HibernateDelay:     defaultHibernateDelay,
		HibernateOnACPower: true,
		SuspendEstimation:  defaultSuspendEstimation,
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
	c.finish()
	c.Sources = confPaths(files)
	return c
}

// legacySleepKeys are the keys systemd and elogind removed (both
// DISABLED_LEGACY): a hibernation and a hybrid sleep always write
// "disk", the hybrid mode is always "suspend", and SuspendMode= has no
// successor. They are reported with systemd's message and do nothing.
var legacySleepKeys = map[string]bool{
	"SuspendMode": true, "HibernateState": true,
	"HybridSleepState": true, "HybridSleepMode": true,
}

// finish applies what depends on every file having been read, as
// parse_sleep_config does after config_parse_standard_file_with_dropins.
func (c *sleepConfig) finish() {
	if c.SuspendState == nil {
		c.SuspendState = append([]string(nil), defaultSuspendState...)
	}
	// sleep_config_validate_state_and_mode: "disk" is a hibernation,
	// with none of hibernation's checks; it is no suspend state.
	if slices.Contains(c.SuspendState, "disk") {
		c.SuspendState = slices.DeleteFunc(c.SuspendState, func(s string) bool { return s == "disk" })
		c.Warnings = append(c.Warnings, "sleep.conf: sleep state 'disk' is not supported by operation suspend, ignoring")
	}
	if slices.Contains(c.HibernateMode, "suspend") {
		c.Warnings = append(c.Warnings, "sleep.conf: sleep mode 'suspend' should not be used by operation hibernate; use hybrid-sleep instead")
	}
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
			if !c.suspendStateSet {
				c.SuspendState, c.suspendStateSet = nil, true
			}
			c.SuspendState = strvAssign(c.SuspendState, value)
		case "HibernateDelaySec":
			c.HibernateDelay = bc.seconds(value, key, where, c.HibernateDelay)
		case "MemorySleepMode":
			c.MemorySleepMode = strings.Fields(value)
		case "HibernateMode":
			c.HibernateMode = strings.Fields(value)
		case "HibernateOnACPower":
			c.HibernateOnACPower = bc.boolean(value, key, where, c.HibernateOnACPower)
		case "SuspendEstimationSec":
			// systemd's: how long suspend-then-hibernate stays suspended
			// between battery readings while it learns the discharge
			// rate, HibernateDelaySec unset. Nothing here estimates the
			// battery: HibernateDelaySec (2 hours by default) is the
			// whole suspend. Read, so a bad value is reported, and said
			// to have no effect.
			c.SuspendEstimation = bc.seconds(value, key, where, c.SuspendEstimation)
			if c.SuspendEstimation == 0 {
				c.SuspendEstimation = defaultSuspendEstimation
			}
			c.Warnings = append(c.Warnings, fmt.Sprintf(
				"%s: %s= has no effect: slinit-logind does not estimate the battery; "+
					"suspend-then-hibernate suspends for HibernateDelaySec=", where, key))
		case "SuspendByUsing":
			c.SuspendByUsing = c.sleepPrograms(c.SuspendByUsing, value, key, where)
		case "HibernateByUsing":
			c.HibernateByUsing = c.sleepPrograms(c.HibernateByUsing, value, key, where)
		case "HandleNvidiaSleep":
			c.HandleNvidiaSleep = bc.boolean(value, key, where, c.HandleNvidiaSleep)
		case "AllowPowerOffInterrupts", "AllowSuspendInterrupts":
			// elogind's: a system-shutdown or system-sleep script that
			// fails, or prints "error", "failed", "critical" or
			// "cancelled", cancels the operation. Those scripts are
			// run by PID 1 here (pkg/shutdown), where a failing one is
			// logged and never cancels anything: elogind's default.
			if bc.boolean(value, key, where, false) {
				c.Warnings = append(c.Warnings, fmt.Sprintf(
					"%s: %s=yes is not supported: the hook scripts are run by PID 1, and a failing one "+
						"never cancels the operation (as %s=no)", where, key, key))
			}
		case "BroadcastPowerOffInterrupts", "BroadcastSuspendInterrupts":
			// Walls elogind's cancellation above; with nothing ever
			// cancelled there is nothing to broadcast.
			bc.boolean(value, key, where, true)
			c.Warnings = append(c.Warnings, fmt.Sprintf(
				"%s: %s= has no effect: hook scripts never interrupt a sleep or shutdown here", where, key))
		default:
			if legacySleepKeys[key] {
				c.Warnings = append(c.Warnings, fmt.Sprintf(
					"%s: support for option %s= has been removed and it is ignored", where, key))
			} else {
				c.Warnings = append(c.Warnings, fmt.Sprintf("%s: unknown key %q in section [Sleep]; ignored", where, key))
			}
		}
	}
	c.Warnings = append(c.Warnings, bc.Warnings...)
}

// sleepPrograms reads SuspendByUsing= or HibernateByUsing=, elogind's
// config_parse_strv: a repeated key adds, an empty one resets. elogind
// execlp()s each name, so a bare name was looked up in PATH; here each
// must be an absolute clean path (control.CheckSuspendUsingPath), as
// the program PID 1 runs as root must be the one named. One that is not,
// or one past control.SuspendUsingMax, is reported and left out. A
// program missing or not executable now is reported too, and kept: it
// may be installed later, and PID 1 checks it again, ownership included,
// when it runs it.
func (c *sleepConfig) sleepPrograms(cur []string, value, key, where string) []string {
	f := strings.Fields(value)
	if len(f) == 0 {
		return nil
	}
	for _, p := range f {
		if err := control.CheckSuspendUsingPath(p); err != nil {
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s: %s=: %v; ignored", where, key, err))
			continue
		}
		if len(cur) == control.SuspendUsingMax {
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s: %s=: more than %d programs; %s ignored",
				where, key, control.SuspendUsingMax, p))
			continue
		}
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0 {
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s: %s=: %s is not an executable file (yet)", where, key, p))
		}
		cur = append(cur, p)
	}
	return cur
}

// using is the programs PID 1 runs instead of writing state: elogind's
// HibernateByUsing= for a hibernation and a hybrid sleep, SuspendByUsing=
// for a suspend (execute_external).
func (c sleepConfig) using(state string) []string {
	switch state {
	case "disk", "hybrid":
		return c.HibernateByUsing
	case "mem", "standby", "freeze":
		return c.SuspendByUsing
	}
	return nil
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
// systemd; "mem" when it offers none of them, so the error names it,
// and "" when the list is empty: no suspend is configured.
func (c sleepConfig) suspendState() string {
	if len(c.SuspendState) == 0 {
		return ""
	}
	for _, s := range c.SuspendState {
		if canSleep(s) == "yes" {
			return s
		}
	}
	return "mem"
}

// modeSupported is systemd's sleep_mode_supported: no modes configured
// is the kernel's choice, so yes; otherwise one of them must be among
// those path lists ("s2idle [deep]", "[platform] shutdown ...").
func modeSupported(path string, modes []string) bool {
	if len(modes) == 0 {
		return true
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, tok := range strings.Fields(string(b)) {
		if slices.Contains(modes, strings.Trim(tok, "[]")) {
			return true
		}
	}
	return false
}

// modesSupported is the mode half of systemd's sleep_supported_internal
// for a method: a suspend whose states include "mem", and a hybrid
// sleep (its disk mode is "suspend"), need a MemorySleepMode= the
// kernel has (sleep_needs_mem_sleep); a hibernation needs a
// HibernateMode= it has; suspend-then-hibernate needs both halves. A
// suspend with no state configured is not supported.
func (c sleepConfig) modesSupported(method string) bool {
	suspend := func() bool {
		if len(c.SuspendState) == 0 {
			return false
		}
		return !slices.Contains(c.SuspendState, "mem") || modeSupported(memSleepPath, c.MemorySleepMode)
	}
	hibernate := func() bool { return modeSupported(powerDiskPath, c.HibernateMode) }
	switch method {
	case "Hibernate":
		return hibernate()
	case "HybridSleep":
		return modeSupported(memSleepPath, c.MemorySleepMode)
	case "SuspendThenHibernate":
		return suspend() && hibernate()
	}
	return suspend()
}

// powerDiskPath and powerStatePath are sysfs. Variables for the tests.
var (
	powerDiskPath  = "/sys/power/disk"
	powerStatePath = "/sys/power/state"
)

// procSwapsPath and powerResumePath say where a hibernation image can go
// and where the kernel looks for one at boot. Variables for the tests.
var (
	procSwapsPath   = "/proc/swaps"
	powerResumePath = "/sys/power/resume"
)

// hibernationPossible reports whether there is a swap to write the image
// to, and a resume device for the next boot to find it on (resume=, or
// what the initramfs wrote there): the two parts of systemd's
// hibernation_is_safe without which the session is lost or the kernel
// refuses. A zram swap is memory, and a deleted swap file is out of the
// resume device's reach. A file that cannot be read objects to nothing.
func hibernationPossible() bool {
	if b, err := os.ReadFile(powerResumePath); err == nil && strings.TrimSpace(string(b)) == "0:0" {
		return false
	}
	b, err := os.ReadFile(procSwapsPath)
	if err != nil {
		return true
	}
	for i, line := range strings.Split(string(b), "\n") {
		// Padded with blanks and tabs; other white space can be in a name.
		f := strings.FieldsFunc(line, func(c rune) bool { return c == ' ' || c == '\t' })
		if i == 0 || len(f) < 2 { // the header, the last line
			continue
		}
		switch f[1] {
		case "file":
			if !strings.HasSuffix(f[0], `\040(deleted)`) {
				return true
			}
		case "partition":
			if !strings.HasPrefix(f[0], "/dev/zram") {
				return true
			}
		}
	}
	return false
}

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
func (m *manager) suspendThenHibernate(state string, delay time.Duration, uid uint32) *dbus.Error {
	delay = max(delay, time.Second)
	cfg := m.sleepConf()
	for {
		fired, release, err := armWakeAlarm(delay)
		if err != nil {
			return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
				[]any{fmt.Sprintf("Cannot set a wake alarm to come back and hibernate: %v", err)})
		}
		serr := m.sleepViaInit(state, uid)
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
	return m.sleepViaInit("disk", uid)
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

// sleepUnsupported is the refusal of a sleep the configuration or the
// kernel does not allow, nil when it can be tried. SuspendByUsing= and
// HibernateByUsing= programs do the sleep in the kernel's place, so what
// the kernel offers is not asked for a sleep they perform.
func (m *manager) sleepUnsupported(method string) *dbus.Error {
	c := m.sleepConf()
	if !c.sleepAllowed(method) {
		return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
			[]any{fmt.Sprintf("Sleep verb %q is disabled by configuration", method)})
	}
	using := c.HibernateByUsing
	if method == "Suspend" {
		using = c.SuspendByUsing
	}
	if len(using) > 0 || m.sleepCapability(method) == "yes" {
		return nil
	}
	return dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
		[]any{fmt.Sprintf("Sleep verb %q is not configured, or the kernel does not support it", method)})
}

// sleepCapability is the Can* probe for a method: "na" when sleep.conf
// disallows it, else what the kernel offers.
func (m *manager) sleepCapability(method string) string {
	if !m.sleepConf().sleepAllowed(method) || !m.sleepConf().modesSupported(method) {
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
