package main

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// Configuration for the button and lid handlers.
//
// Until now every Handle*Key and HandleLidSwitch property returned
// "ignore", and that was the honest answer: there was no watcher, so
// claiming "suspend" would have been a lie. With a watcher there is
// something to configure, and the properties report what is configured.
//
// The file is systemd's logind.conf format — an INI with a [Login]
// section — because that is what the configuration being replaced looks
// like. A Sunlight box migrating off elogind already has one, so
// /etc/elogind/logind.conf is read when slinit's own file is absent
// rather than making the operator copy it across.

// buttonAction is what to do when a button is pressed or a lid shuts.
type buttonAction string

const (
	actionIgnore               buttonAction = "ignore"
	actionPoweroff             buttonAction = "poweroff"
	actionReboot               buttonAction = "reboot"
	actionHalt                 buttonAction = "halt"
	actionSuspend              buttonAction = "suspend"
	actionHibernate            buttonAction = "hibernate"
	actionHybridSleep          buttonAction = "hybrid-sleep"
	actionSuspendThenHibernate buttonAction = "suspend-then-hibernate"
	actionLock                 buttonAction = "lock"
	// actionSecureAttentionKey emits SecureAttentionKey (systemd 257):
	// a display manager listening for it brings up its login screen.
	actionSecureAttentionKey buttonAction = "secure-attention-key"
	actionSleep              buttonAction = "sleep"
	actionKexec              buttonAction = "kexec"
	actionSoftReboot         buttonAction = "soft-reboot"
)

// knownActions is the set accepted from the config file. An unknown
// value is reported and falls back to "ignore": a typo that silently
// became "poweroff" would be the worst possible failure, and one that
// silently became "ignore" without saying so would leave an operator
// wondering why their lid does nothing.
var knownActions = map[buttonAction]struct{}{
	actionIgnore: {}, actionPoweroff: {}, actionReboot: {}, actionHalt: {},
	actionSuspend: {}, actionHibernate: {}, actionHybridSleep: {},
	actionSuspendThenHibernate: {}, actionLock: {}, actionSecureAttentionKey: {},
	actionSleep: {}, actionKexec: {}, actionSoftReboot: {},
}

// sleepActionOrder is the order the "sleep" action tries the operations
// SleepOperation= allows, systemd's: the ones without a delay first,
// hybrid-sleep before suspend since it implies one, hibernation last.
var sleepActionOrder = []buttonAction{
	actionSuspendThenHibernate, actionHybridSleep, actionSuspend, actionHibernate,
}

// defaultSleepOperation is what SleepOperation= is unset. systemd's is
// "suspend-then-hibernate suspend hibernate"; here it is suspend alone,
// which is what Manager.Sleep always did, so that a machine able to
// hibernate does not start hibernating after HibernateDelaySec= on
// upgrade with nothing having asked for it.
var defaultSleepOperation = []buttonAction{actionSuspend}

// buttonConfig holds the handler settings. Zero value is every handler
// off, which is what a machine with no config file gets — the behaviour
// before this existed.
type buttonConfig struct {
	PowerKey     buttonAction
	SuspendKey   buttonAction
	HibernateKey buttonAction
	RebootKey    buttonAction

	// Whether the key's or lid's action ignores block locks on what it
	// does (shutdown, sleep); its own handle-* lock always counts.
	// systemd's defaults: no for the keys, yes for the lid.
	PowerKeyIgnoreInhibited     bool
	SuspendKeyIgnoreInhibited   bool
	HibernateKeyIgnoreInhibited bool
	RebootKeyIgnoreInhibited    bool
	LidSwitchIgnoreInhibited    bool

	// The long-press actions: holding the key 5 s runs these instead.
	PowerKeyLongPress     buttonAction
	SuspendKeyLongPress   buttonAction
	HibernateKeyLongPress buttonAction
	RebootKeyLongPress    buttonAction

	LidSwitch              buttonAction
	LidSwitchExternalPower buttonAction
	SecureAttentionKey     buttonAction // HandleSecureAttentionKey= (Ctrl+Alt+Shift+Esc)
	LidSwitchDocked        buttonAction

	// SleepOperation is SleepOperation=: the sleeps the "sleep" action
	// may pick, in sleepActionOrder; nil is defaultSleepOperation.
	SleepOperation []buttonAction

	// HoldoffTimeout suppresses lid events for this long after start-up
	// and after each wake. Without it a machine whose lid switch reports
	// "closed" as it resumes suspends again immediately, which reads to
	// the operator as a laptop that will not wake up.
	HoldoffTimeout time.Duration

	// InhibitDelayMax caps the wait for delay locks. Config can shorten
	// or lengthen the 5s default.
	InhibitDelayMax time.Duration

	// IdleAction runs once the machine has been idle for IdleActionSec
	// (idle.go). Off by default, as in systemd.
	IdleAction    buttonAction
	IdleActionSec time.Duration

	// StopIdleSession ends a user session idle that long; 0 is
	// systemd's "infinity", never.
	StopIdleSession time.Duration

	// What a logout cleans up (cleanup.go). KillExcludeUsers nil means
	// unset, which systemd reads as "root".
	KillUserProcesses bool
	KillOnlyUsers     []string
	KillExcludeUsers  []string
	RemoveIPC         bool
	// WallMessages is logind.conf's WallMessages= (default yes): the
	// initial EnableWallMessages.
	WallMessages bool
	// UserStopDelay is UserStopDelaySec=: how long a user's service
	// manager outlives their last session (usermanager.go); negative is
	// "infinity", never stopped.
	UserStopDelay time.Duration

	// SessionsMax and InhibitorsMax cap the sessions and the inhibitor
	// locks held at once (systemd's defaults, 8192 each). Reaching
	// either refuses the next with LimitsExceeded.
	SessionsMax   uint64
	InhibitorsMax uint64

	// DesignatedMaintenanceTime= (systemd 257): the calendar expression
	// a ScheduleShutdown for "the next maintenance window" (usec
	// UINT64_MAX; shutdown --when=auto) waits for. Empty: none, and
	// such a request is a minute from now.
	MaintenanceTime     string
	maintenanceCalendar *service.CalendarSpec

	// RuntimeDirectorySize= in bytes, a percentage already scaled to
	// physical memory; 0 is unset, systemd's 10% (runtimedirsize.go).
	// RuntimeDirectoryInodesMax= counts only when runtimeDirInodesSet,
	// since 0 is a value there (tmpfs: no inode limit).
	RuntimeDirectorySize      uint64
	RuntimeDirectoryInodesMax uint64
	runtimeDirInodesSet       bool

	// NAutoVTs= and ReserveVT= (autovt.go); 0 is none, the default here.
	NAutoVTs, ReserveVT uint32

	// explicitExternalPower records whether the file set
	// HandleLidSwitchExternalPower, so an operator who wrote "ignore"
	// there on purpose is not overridden by the rule that otherwise
	// makes it follow HandleLidSwitch.
	explicitExternalPower bool

	// Sources are the files read, in the order applied (debug log).
	Sources []string

	// Warnings collects what was wrong with the files so the caller can
	// log it. Parsing never fails: a daemon that refuses to start
	// because of one bad line takes the desktop with it.
	Warnings []string
}

// defaultUserStopDelay is systemd's UserStopDelaySec= default; a
// variable so the tests that end sessions schedule no stop.
var defaultUserStopDelay = 10 * time.Second

// defaultButtonConfig returns the settings used when no file is found.
//
// Deliberately all-"ignore", which is NOT systemd's default (it powers
// off on the power key and suspends on lid close). Turning those on for
// every existing installation the moment this daemon gains a watcher
// would change what the hardware does on upgrade, with no file edited to
// ask for it. An operator opts in.
func defaultButtonConfig() buttonConfig {
	return buttonConfig{
		WallMessages: true,
		PowerKey:     actionIgnore, SuspendKey: actionIgnore,
		HibernateKey: actionIgnore, RebootKey: actionIgnore,
		PowerKeyLongPress: actionIgnore, SuspendKeyLongPress: actionIgnore,
		HibernateKeyLongPress: actionIgnore, RebootKeyLongPress: actionIgnore,
		SecureAttentionKey:     actionIgnore,
		LidSwitch:              actionIgnore,
		LidSwitchExternalPower: actionIgnore, LidSwitchDocked: actionIgnore,
		LidSwitchIgnoreInhibited: true,
		HoldoffTimeout:           30 * time.Second,
		InhibitDelayMax:          inhibitDelayMax,
		IdleAction:               actionIgnore,
		IdleActionSec:            30 * time.Minute,
		UserStopDelay:            defaultUserStopDelay,
		SessionsMax:              defaultSessionsMax,
		InhibitorsMax:            defaultInhibitorsMax,
	}
}

// loadButtonConfig reads logind.conf and its drop-ins (confdirs.go). No
// file at all is not an error — it means the defaults, which is every
// handler off.
func loadButtonConfig() buttonConfig {
	cfg := defaultButtonConfig()
	files, warnings := readConfFiles(confLayoutFor("logind.conf"))
	cfg.Warnings = append(cfg.Warnings, warnings...)
	for _, f := range files {
		cfg.parseFile(f.Data, f.Path)
	}
	cfg.finish()
	cfg.Sources = confPaths(files)
	return cfg
}

// parse reads one logind.conf on its own: parseFile, then finish.
func (c *buttonConfig) parse(text, path string) {
	c.parseFile(text, path)
	c.finish()
}

// parseFile reads the [Login] section of one file. Keys outside it are
// ignored. One inside it that neither systemd nor elogind has is
// reported, as they report it: a misspelt HandleLidSwitch did nothing,
// silently. The few of theirs that mean nothing here are not.
func (c *buttonConfig) parseFile(text, path string) {
	inLogin := false
	for n, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inLogin = strings.EqualFold(line, "[Login]")
			continue
		}
		if !inLogin {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)

		where := fmt.Sprintf("%s:%d", path, n+1)
		switch key {
		case "HandlePowerKey":
			c.PowerKey = c.action(value, key, where)
		case "HandleSuspendKey":
			c.SuspendKey = c.action(value, key, where)
		case "HandleHibernateKey":
			c.HibernateKey = c.action(value, key, where)
		case "PowerKeyIgnoreInhibited":
			c.PowerKeyIgnoreInhibited = c.boolean(value, key, where, c.PowerKeyIgnoreInhibited)
		case "SuspendKeyIgnoreInhibited":
			c.SuspendKeyIgnoreInhibited = c.boolean(value, key, where, c.SuspendKeyIgnoreInhibited)
		case "HibernateKeyIgnoreInhibited":
			c.HibernateKeyIgnoreInhibited = c.boolean(value, key, where, c.HibernateKeyIgnoreInhibited)
		case "RebootKeyIgnoreInhibited":
			c.RebootKeyIgnoreInhibited = c.boolean(value, key, where, c.RebootKeyIgnoreInhibited)
		case "LidSwitchIgnoreInhibited":
			c.LidSwitchIgnoreInhibited = c.boolean(value, key, where, c.LidSwitchIgnoreInhibited)
		case "HandleRebootKey":
			c.RebootKey = c.action(value, key, where)
		case "HandlePowerKeyLongPress":
			c.PowerKeyLongPress = c.action(value, key, where)
		case "HandleSuspendKeyLongPress":
			c.SuspendKeyLongPress = c.action(value, key, where)
		case "HandleHibernateKeyLongPress":
			c.HibernateKeyLongPress = c.action(value, key, where)
		case "HandleRebootKeyLongPress":
			c.RebootKeyLongPress = c.action(value, key, where)
		case "HandleLidSwitch":
			c.LidSwitch = c.action(value, key, where)
		case "HandleLidSwitchExternalPower":
			c.LidSwitchExternalPower = c.action(value, key, where)
		case "HandleLidSwitchDocked":
			c.LidSwitchDocked = c.action(value, key, where)
		case "HandleSecureAttentionKey":
			c.SecureAttentionKey = c.action(value, key, where)
		case "SleepOperation":
			c.SleepOperation = c.sleepOperation(value, key, where)
		case "HoldoffTimeoutSec":
			c.HoldoffTimeout = c.seconds(value, key, where, c.HoldoffTimeout)
		case "InhibitDelayMaxSec":
			c.InhibitDelayMax = c.seconds(value, key, where, c.InhibitDelayMax)
		case "IdleAction":
			c.IdleAction = c.action(value, key, where)
		case "IdleActionSec":
			if strings.EqualFold(value, "infinity") {
				c.IdleActionSec = 0 // never, as 0 is
			} else {
				c.IdleActionSec = c.seconds(value, key, where, c.IdleActionSec)
			}
		case "StopIdleSessionSec":
			if strings.EqualFold(value, "infinity") {
				c.StopIdleSession = 0
			} else {
				c.StopIdleSession = c.seconds(value, key, where, c.StopIdleSession)
			}
		case "UserStopDelaySec":
			if strings.EqualFold(value, "infinity") {
				c.UserStopDelay = -1
			} else {
				c.UserStopDelay = c.seconds(value, key, where, c.UserStopDelay)
			}
		case "KillUserProcesses":
			c.KillUserProcesses = c.boolean(value, key, where, c.KillUserProcesses)
		case "RemoveIPC":
			c.RemoveIPC = c.boolean(value, key, where, c.RemoveIPC)
		case "WallMessages":
			c.WallMessages = c.boolean(value, key, where, c.WallMessages)
		case "DesignatedMaintenanceTime":
			if value == "" {
				c.MaintenanceTime, c.maintenanceCalendar = "", nil
			} else if spec, err := service.ParseCalendar(value); err != nil {
				c.Warnings = append(c.Warnings, fmt.Sprintf("%s: %s=%q: %v; ignored", where, key, value, err))
			} else {
				c.MaintenanceTime, c.maintenanceCalendar = value, spec
			}
		case "SessionsMax":
			c.SessionsMax = c.count(value, key, where, c.SessionsMax)
		case "InhibitorsMax":
			c.InhibitorsMax = c.count(value, key, where, c.InhibitorsMax)
		case "RuntimeDirectorySize":
			c.RuntimeDirectorySize = c.tmpfsSize(value, key, where, c.RuntimeDirectorySize)
		case "RuntimeDirectoryInodesMax":
			if value == "" {
				c.RuntimeDirectoryInodesMax, c.runtimeDirInodesSet = 0, false
			} else if n, ok := c.iecCount(value, key, where); ok {
				c.RuntimeDirectoryInodesMax, c.runtimeDirInodesSet = n, true
			}
		case "KillOnlyUsers":
			c.KillOnlyUsers = strvAssign(c.KillOnlyUsers, value)
		case "KillExcludeUsers":
			// Emptied on purpose is nobody, not the default, which
			// is nil (shallKill).
			if c.KillExcludeUsers = strvAssign(c.KillExcludeUsers, value); c.KillExcludeUsers == nil {
				c.KillExcludeUsers = []string{}
			}
		case "SessionCgroupPrefix":
			// elogind's: make sessions under a cgroup other than the
			// root. Not done here (sessionCgroupPrefix), and the
			// property says so; a prefix asked for is reported, never
			// silently dropped.
			if value != "" {
				c.Warnings = append(c.Warnings, fmt.Sprintf(
					"%s: %s=%q is not supported: slinit-logind makes sessions at the cgroup root; ignored",
					where, key, value))
			}
		case "NAutoVTs":
			if n, err := strconv.ParseUint(value, 10, 32); err != nil || n > maxAutoVTs {
				c.Warnings = append(c.Warnings, fmt.Sprintf(
					"%s: %s=%q is not a number from 0 to %d; keeping %d", where, key, value, maxAutoVTs, c.NAutoVTs))
			} else {
				c.NAutoVTs = uint32(n)
			}
		case "ReserveVT":
			if n, err := strconv.ParseUint(value, 10, 32); err != nil || n > 63 {
				c.Warnings = append(c.Warnings, fmt.Sprintf(
					"%s: %s=%q is not a terminal number from 0 to 63; keeping %d", where, key, value, c.ReserveVT))
			} else {
				c.ReserveVT = uint32(n)
			}
		case "UserTasksMax", "DelegateSessionCgroups":
			// Keys systemd or elogind know and nothing here acts on:
			// systemd dropped the first itself.
		default:
			c.Warnings = append(c.Warnings, fmt.Sprintf("%s: unknown key %q in section [Login]; ignored", where, key))
		}
	}
}

// finish applies what depends on the configuration as a whole, once
// the main file and every drop-in are read.
func (c *buttonConfig) finish() {
	// systemd's rule: an unset HandleLidSwitchExternalPower follows
	// HandleLidSwitch, so configuring the plain one is enough for a
	// machine that behaves the same on battery and mains. Applied after
	// every file is read, so neither key order nor which file sets which
	// key matters.
	if c.LidSwitchExternalPower == actionIgnore && c.LidSwitch != actionIgnore &&
		!c.explicitExternalPower {
		c.LidSwitchExternalPower = c.LidSwitch
	}
}

func (c *buttonConfig) action(value, key, where string) buttonAction {
	if key == "HandleLidSwitchExternalPower" {
		c.explicitExternalPower = true
	}
	a := buttonAction(strings.ToLower(value))
	if _, ok := knownActions[a]; !ok {
		c.Warnings = append(c.Warnings, fmt.Sprintf(
			"%s: %s=%q is not a known action; treating as ignore", where, key, value))
		return actionIgnore
	}
	return a
}

// sleepOperation reads SleepOperation=, as systemd's
// config_parse_handle_action_sleep: a list of sleep operations, each
// assignment replacing the last; a word that is not one is reported and
// skipped, and a list with none left (or empty) is the default.
func (c *buttonConfig) sleepOperation(value, key, where string) []buttonAction {
	set := map[buttonAction]bool{}
	for _, w := range strings.Fields(value) {
		a := buttonAction(strings.ToLower(strings.Trim(w, `"'`)))
		if !slices.Contains(sleepActionOrder, a) {
			c.Warnings = append(c.Warnings, fmt.Sprintf(
				"%s: %s: %q is not a sleep operation; ignored", where, key, w))
			continue
		}
		set[a] = true
	}
	var out []buttonAction
	for _, a := range sleepActionOrder {
		if set[a] {
			out = append(out, a)
		}
	}
	return out
}

// sleepOperations is SleepOperation= in force.
func (c buttonConfig) sleepOperations() []buttonAction {
	if len(c.SleepOperation) == 0 {
		return defaultSleepOperation
	}
	return c.SleepOperation
}

// seconds accepts a bare number of seconds, systemd's shorthand for this
// family of keys, and also a Go duration so "500ms" is not a parse
// error for someone who tries it.
// strvAssign is systemd's config_parse_strv: an empty assignment resets
// the list (to unset, so KillExcludeUsers= falls back to "root"), and a
// repeated key appends.
func strvAssign(cur []string, value string) []string {
	f := strings.Fields(value)
	if len(f) == 0 {
		return nil
	}
	return append(cur, f...)
}

// boolean reads systemd's booleans; anything else keeps the fallback.
func (c *buttonConfig) boolean(value, key, where string, fallback bool) bool {
	switch strings.ToLower(value) {
	case "1", "yes", "y", "true", "t", "on":
		return true
	case "0", "no", "n", "false", "f", "off":
		return false
	}
	c.Warnings = append(c.Warnings, fmt.Sprintf(
		"%s: %s=%q is not a boolean; keeping %v", where, key, value, fallback))
	return fallback
}

// count reads a non-negative decimal integer, systemd's
// config_parse_uint64. A sign, a fraction, garbage or a number past
// 2^64-1 keeps the fallback and says so.
func (c *buttonConfig) count(value, key, where string, fallback uint64) uint64 {
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		c.Warnings = append(c.Warnings, fmt.Sprintf(
			"%s: %s=%q is not a non-negative integer; keeping %d", where, key, value, fallback))
		return fallback
	}
	return n
}

func (c *buttonConfig) seconds(value, key, where string, fallback time.Duration) time.Duration {
	if n, err := strconv.Atoi(value); err == nil {
		if n < 0 {
			c.Warnings = append(c.Warnings, fmt.Sprintf(
				"%s: %s=%q is negative; keeping %s", where, key, value, fallback))
			return fallback
		}
		return time.Duration(n) * time.Second
	}
	// systemd's own time spans, which is what logind.conf files hold:
	// "30min", "1h 30min", "5s".
	if d, ok := config.SystemdTimespan(value); ok {
		return d
	}
	if d, err := time.ParseDuration(value); err == nil && d >= 0 {
		return d
	}
	c.Warnings = append(c.Warnings, fmt.Sprintf(
		"%s: %s=%q is not a number of seconds; keeping %s", where, key, value, fallback))
	return fallback
}

// lidAction picks which of the three lid settings applies right now.
// Docked wins over external power, matching systemd: a docked laptop
// with the lid shut is a desktop.
func (c *buttonConfig) lidAction(docked, externalPower bool) buttonAction {
	switch {
	case docked:
		return c.LidSwitchDocked
	case externalPower:
		return c.LidSwitchExternalPower
	default:
		return c.LidSwitch
	}
}

// doAction performs one action: the keys, the lid and IdleAction all go
// through here, so each lands on the announced shutdown path and the
// sleep handshake rather than on a door of its own.
func (m *manager) doAction(action buttonAction) *dbus.Error {
	return m.doActionOpts(action, "", false)
}

// doActionOpts is doAction; ignoreBlock lets a sleep through a block lock
// on sleep (a key or lid set to *IgnoreInhibited=yes). Delay locks are
// waited out either way. seat is where the key pressed is, "" for an
// action no key asked for.
func (m *manager) doActionOpts(action buttonAction, seat string, ignoreBlock bool) *dbus.Error {
	err, note := m.doActionNote(action, seat, ignoreBlock)
	if note != "" {
		logindLogf("%s", note)
	}
	return err
}

// doActionNote is doActionOpts that hands back, rather than logs, the
// note that a sleep was turned into a suspend, so a caller that repeats
// the action (the lid re-check) can keep the note from repeating with it.
func (m *manager) doActionNote(action buttonAction, seat string, ignoreBlock bool) (derr *dbus.Error, note string) {
	switch action {
	case actionLock:
		return m.lockAllSessions(true), ""
	case actionPoweroff:
		return m.shutdown("poweroff"), ""
	case actionReboot:
		return m.shutdown("reboot"), ""
	case actionHalt:
		return m.shutdown("halt"), ""
	case actionKexec:
		return m.shutdown("kexec"), ""
	case actionSoftReboot:
		return m.shutdown("soft-reboot"), ""
	case actionSleep:
		v, derr := m.selectSleep()
		if derr != nil {
			return derr, ""
		}
		v.ignoreBlock = ignoreBlock
		return m.sleep(v), ""
	case actionSuspend, actionHibernate, actionHybridSleep, actionSuspendThenHibernate:
		v := m.sleepVerbFor(action)
		// As systemd's handle_action_sleep_execute: a suspend is what
		// the key or lid gets when the sleep it asks for cannot be had.
		if derr := m.sleepUnsupported(v.method); derr != nil {
			if action == actionSuspend || m.sleepUnsupported("Suspend") != nil {
				return derr, ""
			}
			note = fmt.Sprintf("%s is not supported here, suspending instead", action)
			v = m.suspendVerb("Suspend")
		}
		v.ignoreBlock = ignoreBlock
		return m.sleep(v), note
	case actionSecureAttentionKey:
		m.emitSecureAttentionKey(seat)
	}
	return nil, ""
}

// sleepVerbFor is the sleep a sleep action performs.
func (m *manager) sleepVerbFor(a buttonAction) sleepVerb {
	switch a {
	case actionHibernate:
		return sleepVerb{method: "Hibernate", state: "disk"}
	case actionHybridSleep:
		return sleepVerb{method: "HybridSleep", state: "hybrid"}
	case actionSuspendThenHibernate:
		return sleepVerb{method: "SuspendThenHibernate", state: sthState}
	}
	return m.suspendVerb("Suspend")
}

// selectSleep is systemd's handle_action_sleep_select: the first of the
// operations SleepOperation= allows, in sleepActionOrder, that sleep.conf
// allows and the machine supports. The "sleep" action and Manager.Sleep
// perform it.
func (m *manager) selectSleep() (sleepVerb, *dbus.Error) {
	ops := m.buttonCfg().sleepOperations()
	for _, a := range sleepActionOrder {
		if !slices.Contains(ops, a) {
			continue
		}
		if v := m.sleepVerbFor(a); m.sleepCapability(v.method) == "yes" {
			return v, nil
		}
	}
	return sleepVerb{}, dbus.NewError("org.freedesktop.login1.SleepVerbNotSupported",
		[]any{"None of the configured sleep operations are supported"})
}

// sakHook, when set, sees each SecureAttentionKey emission (tests).
var sakHook func(seat string)

// emitSecureAttentionKey is systemd 257's SecureAttentionKey(seat_id,
// object_path) on the manager, for the display manager to act on: only
// for a key pressed on a seat there is, as systemd's.
func (m *manager) emitSecureAttentionKey(seat string) {
	if seat == "" || !seatKnown(seat) {
		m.dbgf("secure attention key on seat %q: no such seat", seat)
		return
	}
	if sakHook != nil {
		sakHook(seat)
	}
	fmt.Fprintf(os.Stderr, "slinit-logind: Secure Attention Key sequence pressed on seat %s\n", seat)
	if m.conn == nil {
		return
	}
	m.emit(dbus.ObjectPath(objPath), iface+".SecureAttentionKey", seat, seatPath(seat))
}

// actionInhibitClass is the block-lock class an action is held back by.
func actionInhibitClass(a buttonAction) string {
	switch a {
	case actionPoweroff, actionReboot, actionHalt, actionKexec, actionSoftReboot:
		return "shutdown"
	case actionSuspend, actionHibernate, actionHybridSleep, actionSuspendThenHibernate, actionSleep:
		return "sleep"
	}
	return ""
}
