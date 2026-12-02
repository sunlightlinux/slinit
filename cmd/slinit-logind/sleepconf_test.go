package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSleepConfigParse(t *testing.T) {
	c := defaultSleepConfig()
	if !c.allowHybrid() || !c.allowSTH() || c.HibernateDelay != 2*time.Hour {
		t.Fatalf("defaults %+v", c)
	}
	c.parse("[Sleep]\nAllowHibernation=no\nSuspendState=freeze\nHibernateDelaySec=45min\n", "t")
	if c.AllowHibernation || !c.AllowSuspend {
		t.Errorf("allow: %+v", c)
	}
	// Hybrid and suspend-then-hibernate follow hibernation unless set.
	if c.allowHybrid() || c.allowSTH() {
		t.Error("hybrid/STH allowed with hibernation off")
	}
	if c.HibernateDelay != 45*time.Minute || len(c.SuspendState) != 1 || c.SuspendState[0] != "freeze" {
		t.Errorf("parsed %+v", c)
	}
	// An explicit yes does not override hibernation being off: the
	// operation is made of a hibernation.
	c.parse("[Sleep]\nAllowSuspendThenHibernate=yes\n", "t")
	if c.allowSTH() {
		t.Error("AllowSuspendThenHibernate=yes with AllowHibernation=no allowed it")
	}
	c = defaultSleepConfig()
	c.parse("[Sleep]\nAllowHybridSleep=no\n", "t")
	if c.allowHybrid() || !c.allowSTH() {
		t.Error("AllowHybridSleep=no not honoured, or leaked into suspend-then-hibernate")
	}
}

// Disallowed in sleep.conf: Can* says "na", the call is refused before
// anything is announced or asked of PID 1.
func TestSleepDisallowedByConfig(t *testing.T) {
	log := stubSlinitctl(t, 0)
	fixedCapability(t, "yes")
	c := defaultSleepConfig()
	c.AllowHibernation = false
	m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &c}
	for _, method := range []string{"Hibernate", "HybridSleep", "SuspendThenHibernate"} {
		if got := m.sleepCapability(method); got != "na" {
			t.Errorf("%s capability %q, want na", method, got)
		}
	}
	if got := m.sleepCapability("Suspend"); got != "yes" {
		t.Errorf("Suspend capability %q", got)
	}
	err := m.sleep(sleepVerb{method: "Hibernate", state: "disk"})
	if err == nil || err.Name != "org.freedesktop.login1.SleepVerbNotSupported" {
		t.Errorf("Hibernate: %v", err)
	}
	if readArgs(log) != "" || m.preparingForSleepNow() {
		t.Error("a disallowed sleep reached PID 1 or was announced")
	}
}

func TestHybridSleepAsksForHybrid(t *testing.T) {
	log := stubSlinitctl(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}
	if err := m.sleep(sleepVerb{method: "HybridSleep", state: "hybrid"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(readArgs(log)); !strings.HasSuffix(got, "suspend --no-coordination hybrid") {
		t.Errorf("PID 1 asked %q, want the hybrid state", got)
	}
}

// fakeAlarm stands in for the wake alarm: firing says whether it expired.
func fakeAlarm(t *testing.T, firing bool) *bool {
	t.Helper()
	released := new(bool)
	prev := armWakeAlarm
	armWakeAlarm = func(d time.Duration) (func() bool, func(), error) {
		return func() bool { return firing }, func() { *released = true }, nil
	}
	t.Cleanup(func() { armWakeAlarm = prev })
	return released
}

// Woken by the alarm: hibernate. Woken by the user before it: stay up.
func TestSuspendThenHibernate(t *testing.T) {
	for _, c := range []struct {
		fired     bool
		hibernate bool
	}{{true, true}, {false, false}} {
		log := stubSlinitctl(t, 0)
		released := fakeAlarm(t, c.fired)
		cfg := defaultSleepConfig()
		cfg.HibernateDelay = 30 * time.Minute
		cfg.SuspendState = []string{"nosuchstate"} // falls back to mem
		m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &cfg}

		if err := m.sleep(sleepVerb{method: "SuspendThenHibernate", state: sthState}); err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(readArgs(log)), "\n")
		if !strings.HasSuffix(lines[0], " mem") {
			t.Errorf("first sleep %q, want mem", lines[0])
		}
		hibernated := len(lines) == 2 && strings.HasSuffix(lines[1], " disk")
		if hibernated != c.hibernate {
			t.Errorf("alarm fired %v: PID 1 asked %q, hibernate want %v", c.fired, lines, c.hibernate)
		}
		if !*released {
			t.Error("the wake alarm was not released")
		}
		if m.preparingForSleepNow() {
			t.Error("still announced as preparing after the sleep")
		}
	}
}

// MemorySleepMode= and HibernateMode= are written before the sleep that
// uses them, the first the kernel takes; none taken fails the sleep
// before it reaches PID 1.
func TestSleepModes(t *testing.T) {
	log := stubSlinitctl(t, 0)
	dir := t.TempDir()
	mem, disk := filepath.Join(dir, "mem_sleep"), filepath.Join(dir, "disk")
	pm, pd := memSleepPath, powerDiskPath
	memSleepPath, powerDiskPath = mem, disk
	t.Cleanup(func() { memSleepPath, powerDiskPath = pm, pd })
	os.WriteFile(mem, nil, 0o644)
	os.WriteFile(disk, nil, 0o644)

	cfg := defaultSleepConfig()
	cfg.MemorySleepMode = []string{"deep"}
	cfg.HibernateMode = []string{"shutdown"}
	m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &cfg}
	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(mem); string(b) != "deep" {
		t.Errorf("mem_sleep = %q, want deep", b)
	}
	if err := m.sleep(sleepVerb{method: "Hibernate", state: "disk"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(disk); string(b) != "shutdown" {
		t.Errorf("disk = %q, want shutdown", b)
	}

	before := readArgs(log)
	memSleepPath = filepath.Join(dir, "absent", "mem_sleep")
	if err := m.sleep(sleepVerb{method: "Suspend", state: "mem"}); err == nil {
		t.Error("a mode the kernel did not take still suspended")
	}
	if readArgs(log) != before {
		t.Error("the failed sleep reached PID 1")
	}
}

// HibernateOnACPower=no: an alarm on AC suspends again instead of
// hibernating; on battery it hibernates.
func TestHibernateOnACPower(t *testing.T) {
	log := stubSlinitctl(t, 0)
	prevAlarm, prevAC := armWakeAlarm, acPower
	t.Cleanup(func() { armWakeAlarm, acPower = prevAlarm, prevAC })
	armWakeAlarm = func(time.Duration) (func() bool, func(), error) {
		return func() bool { return true }, func() {}, nil
	}
	onAC := 2 // two alarms on AC, then the cable is pulled
	acPower = func() bool { onAC--; return onAC >= 0 }

	cfg := defaultSleepConfig()
	cfg.HibernateOnACPower = false
	cfg.SuspendState = []string{"nosuch"}
	m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &cfg}
	if err := m.sleep(sleepVerb{method: "SuspendThenHibernate", state: sthState}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(readArgs(log)), "\n")
	if len(lines) != 4 || !strings.HasSuffix(lines[3], " disk") || strings.HasSuffix(lines[2], " disk") {
		t.Errorf("PID 1 asked %q, want three suspends then a hibernate", lines)
	}
}

// warningsWith counts the warnings naming every one of words.
func warningsWith(ws []string, words ...string) int {
	n := 0
	for _, w := range ws {
		all := true
		for _, word := range words {
			all = all && strings.Contains(w, word)
		}
		if all {
			n++
		}
	}
	return n
}

// The keys systemd and elogind removed are reported with systemd's
// message, once each, and change nothing.
func TestSleepConfigLegacyKeys(t *testing.T) {
	c := defaultSleepConfig()
	want := defaultSleepConfig()
	c.parse("[Sleep]\nSuspendMode=suspend\nHibernateState=disk\nHybridSleepState=disk\nHybridSleepMode=suspend platform\n", "s.conf")
	c.finish()
	for _, key := range []string{"SuspendMode", "HibernateState", "HybridSleepState", "HybridSleepMode"} {
		if warningsWith(c.Warnings, key+"=", "has been removed") != 1 {
			t.Errorf("%s= not reported as removed: %v", key, c.Warnings)
		}
	}
	if !slices.Equal(c.SuspendState, want.SuspendState) || !slices.Equal(c.HibernateMode, want.HibernateMode) ||
		len(c.MemorySleepMode) != 0 {
		t.Errorf("a removed key changed the configuration: %+v", c)
	}
}

// SuspendState= is systemd's list: repeated it adds, empty it resets to
// the default, and "disk" is dropped with a warning; HibernateMode=
// defaults to platform shutdown, an empty one is the kernel's choice,
// and "suspend" in it is warned about.
func TestSleepConfigLists(t *testing.T) {
	for _, tc := range []struct {
		text     string
		state    []string
		hibMode  []string
		warnings []string
	}{
		{"", []string{"mem", "standby", "freeze"}, []string{"platform", "shutdown"}, nil},
		{"SuspendState=freeze\nSuspendState=standby\n", []string{"freeze", "standby"}, []string{"platform", "shutdown"}, nil},
		{"SuspendState=freeze\nSuspendState=\n", []string{"mem", "standby", "freeze"}, []string{"platform", "shutdown"}, nil},
		{"SuspendState=disk mem\n", []string{"mem"}, []string{"platform", "shutdown"}, []string{"'disk'"}},
		{"HibernateMode=\n", []string{"mem", "standby", "freeze"}, []string{}, nil},
		{"HibernateMode=reboot\nHibernateMode=suspend\n", []string{"mem", "standby", "freeze"}, []string{"suspend"}, []string{"'suspend'", "hybrid-sleep"}},
	} {
		c := defaultSleepConfig()
		c.parse("[Sleep]\n"+tc.text, "s.conf")
		c.finish()
		if !slices.Equal(c.SuspendState, tc.state) {
			t.Errorf("%q: SuspendState %q, want %q", tc.text, c.SuspendState, tc.state)
		}
		if !slices.Equal(c.HibernateMode, tc.hibMode) {
			t.Errorf("%q: HibernateMode %q, want %q", tc.text, c.HibernateMode, tc.hibMode)
		}
		if tc.warnings == nil && len(c.Warnings) != 0 {
			t.Errorf("%q: warnings %v", tc.text, c.Warnings)
		}
		if tc.warnings != nil && warningsWith(c.Warnings, tc.warnings...) != 1 {
			t.Errorf("%q: warnings %v, want one with %q", tc.text, c.Warnings, tc.warnings)
		}
	}
}

// Through loadSleepConfig: a file's SuspendState= replaces the default
// rather than adding to it, and finish runs.
func TestLoadSleepConfigLists(t *testing.T) {
	root := fakeConfRoot(t)
	writeConfFile(t, root, "etc/slinit/sleep.conf", "[Sleep]\nSuspendState=freeze disk\n")
	writeConfFile(t, root, "etc/slinit/sleep.conf.d/50-s.conf", "[Sleep]\nSuspendState=standby\n")
	c := loadSleepConfig()
	if !slices.Equal(c.SuspendState, []string{"freeze", "standby"}) {
		t.Errorf("SuspendState %q, want [freeze standby]", c.SuspendState)
	}
	if warningsWith(c.Warnings, "'disk'") != 1 {
		t.Errorf("warnings %v", c.Warnings)
	}
}

// SuspendState= naming only "disk" leaves no suspend: Can* says na and
// the call is refused before it is announced or reaches PID 1, instead
// of PID 1 suspending to its default.
func TestSuspendWithNoStateConfigured(t *testing.T) {
	log := stubSlinitctl(t, 0)
	c := defaultSleepConfig()
	c.parse("[Sleep]\nSuspendState=disk\n", "s.conf")
	c.finish()
	if len(c.SuspendState) != 0 {
		t.Fatalf("SuspendState %q, want none", c.SuspendState)
	}
	m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &c}
	fixedCapability(t, "yes")
	for _, method := range []string{"Suspend", "Sleep", "SuspendThenHibernate"} {
		if got := m.sleepCapability(method); got != "na" {
			t.Errorf("%s capability %q, want na", method, got)
		}
	}
	for _, v := range []sleepVerb{m.suspendVerb("Suspend"), {method: "SuspendThenHibernate", state: sthState}} {
		err := m.sleep(v)
		if err == nil || err.Name != "org.freedesktop.login1.SleepVerbNotSupported" {
			t.Errorf("%s: %v, want SleepVerbNotSupported", v.method, err)
		}
	}
	if readArgs(log) != "" || m.preparingForSleepNow() {
		t.Error("a sleep with no state reached PID 1 or was announced")
	}
}

// A mode the kernel does not list makes the sleep that needs it "na", as
// systemd's sleep_supported: MemorySleepMode= for a suspend that may use
// "mem" and for a hybrid sleep, HibernateMode= for a hibernation, both
// for suspend-then-hibernate.
func TestSleepCapabilityModes(t *testing.T) {
	fixedCapability(t, "yes")
	dir := t.TempDir()
	pm, pd := memSleepPath, powerDiskPath
	memSleepPath, powerDiskPath = filepath.Join(dir, "mem_sleep"), filepath.Join(dir, "disk")
	t.Cleanup(func() { memSleepPath, powerDiskPath = pm, pd })
	os.WriteFile(memSleepPath, []byte("[s2idle]\n"), 0o644)
	os.WriteFile(powerDiskPath, []byte("[platform] shutdown\n"), 0o644)

	caps := func(text string) map[string]string {
		c := defaultSleepConfig()
		c.parse("[Sleep]\n"+text, "s.conf")
		c.finish()
		m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &c}
		out := map[string]string{}
		for _, method := range []string{"Suspend", "Hibernate", "HybridSleep", "SuspendThenHibernate"} {
			out[method] = m.sleepCapability(method)
		}
		return out
	}
	all := func(v string) map[string]string {
		return map[string]string{"Suspend": v, "Hibernate": v, "HybridSleep": v, "SuspendThenHibernate": v}
	}
	for _, tc := range []struct {
		text string
		want map[string]string
	}{
		{"", all("yes")},
		{"MemorySleepMode=s2idle deep\n", all("yes")},
		{"MemorySleepMode=deep\n", map[string]string{"Suspend": "na", "Hibernate": "yes", "HybridSleep": "na", "SuspendThenHibernate": "na"}},
		// No "mem" among the states: the memory sleep mode is not used.
		{"MemorySleepMode=deep\nSuspendState=freeze\n", map[string]string{"Suspend": "yes", "Hibernate": "yes", "HybridSleep": "na", "SuspendThenHibernate": "yes"}},
		{"HibernateMode=reboot\n", map[string]string{"Suspend": "yes", "Hibernate": "na", "HybridSleep": "yes", "SuspendThenHibernate": "na"}},
		{"HibernateMode=\n", all("yes")},
	} {
		if got := caps(tc.text); !maps.Equal(got, tc.want) {
			t.Errorf("%q: %v, want %v", tc.text, got, tc.want)
		}
	}
}

// A hibernation writes HibernateMode='s default, platform before
// shutdown, as systemd's write_mode: the first the kernel takes.
func TestHibernateModeDefaultWritten(t *testing.T) {
	stubSlinitctl(t, 0)
	dir := t.TempDir()
	pd := powerDiskPath
	powerDiskPath = filepath.Join(dir, "disk")
	t.Cleanup(func() { powerDiskPath = pd })
	os.WriteFile(powerDiskPath, nil, 0o644)
	m := &manager{inhibitors: newInhibitRegistry()} // no sleep.conf: defaults
	if err := m.sleep(sleepVerb{method: "Hibernate", state: "disk"}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(powerDiskPath); string(b) != "platform" {
		t.Errorf("disk = %q, want platform", b)
	}
}

// elogind's interrupt keys and SuspendEstimationSec= are accepted and
// said to have no effect, never silently: the interrupts only when they
// ask for what PID 1's hooks do not do.
func TestSleepConfigNoEffectKeys(t *testing.T) {
	for _, tc := range []struct {
		text string
		warn []string // words of the one warning expected, nil for none
	}{
		{"AllowSuspendInterrupts=yes", []string{"AllowSuspendInterrupts=yes", "not supported"}},
		{"AllowPowerOffInterrupts=yes", []string{"AllowPowerOffInterrupts=yes", "not supported"}},
		{"AllowSuspendInterrupts=no", nil},
		{"BroadcastSuspendInterrupts=no", []string{"BroadcastSuspendInterrupts=", "no effect"}},
		{"BroadcastPowerOffInterrupts=yes", []string{"BroadcastPowerOffInterrupts=", "no effect"}},
		{"SuspendEstimationSec=30min", []string{"SuspendEstimationSec=", "no effect"}},
	} {
		c := defaultSleepConfig()
		c.parse("[Sleep]\n"+tc.text+"\n", "s.conf")
		c.finish()
		switch {
		case tc.warn == nil && len(c.Warnings) != 0:
			t.Errorf("%s: warnings %v", tc.text, c.Warnings)
		case tc.warn != nil && (len(c.Warnings) != 1 || warningsWith(c.Warnings, tc.warn...) != 1):
			t.Errorf("%s: warnings %v, want one with %q", tc.text, c.Warnings, tc.warn)
		}
	}
	c := defaultSleepConfig()
	c.parse("[Sleep]\nSuspendEstimationSec=30min\n", "s.conf")
	if c.SuspendEstimation != 30*time.Minute {
		t.Errorf("SuspendEstimationSec read as %s", c.SuspendEstimation)
	}
}

// SuspendByUsing= and HibernateByUsing= are lists of absolute programs:
// a relative one is reported and left out, a missing one reported and
// kept, an empty value resets.
func TestSleepConfigByUsing(t *testing.T) {
	c := defaultSleepConfig()
	c.parse("[Sleep]\nSuspendByUsing=/bin/sh s2ram /no/such/tool\nHibernateByUsing=/bin/sh\n"+
		"HibernateByUsing=\nHibernateByUsing=/bin/true\n", "s.conf")
	c.finish()
	if !slices.Equal(c.SuspendByUsing, []string{"/bin/sh", "/no/such/tool"}) {
		t.Errorf("SuspendByUsing %q", c.SuspendByUsing)
	}
	if !slices.Equal(c.HibernateByUsing, []string{"/bin/true"}) {
		t.Errorf("HibernateByUsing %q", c.HibernateByUsing)
	}
	if warningsWith(c.Warnings, "s2ram", "not absolute") != 1 ||
		warningsWith(c.Warnings, "/no/such/tool", "not an executable") != 1 || len(c.Warnings) != 2 {
		t.Errorf("warnings %v", c.Warnings)
	}
	for state, want := range map[string][]string{
		"mem": c.SuspendByUsing, "freeze": c.SuspendByUsing, "disk": c.HibernateByUsing,
		"hybrid": c.HibernateByUsing, sthState: nil,
	} {
		if got := c.using(state); !slices.Equal(got, want) {
			t.Errorf("using(%s) = %q, want %q", state, got, want)
		}
	}
	c = defaultSleepConfig()
	c.parse("[Sleep]\nSuspendByUsing=/1 /2 /3 /4 /5 /6 /7 /8 /9\n", "s.conf")
	if len(c.SuspendByUsing) != 8 || warningsWith(c.Warnings, "more than 8") != 1 {
		t.Errorf("nine programs: kept %d, warnings %v", len(c.SuspendByUsing), c.Warnings)
	}
}

// The programs reach PID 1 through slinitctl, the suspend's for a
// suspend and the hibernation's for each half of suspend-then-hibernate
// and for a hybrid sleep; none configured, none passed.
func TestSleepPassesByUsing(t *testing.T) {
	fakeAlarm(t, true)
	cfg := defaultSleepConfig()
	cfg.SuspendState = []string{"nosuch"}
	cfg.SuspendByUsing = []string{"/sbin/s1", "/sbin/s2"}
	cfg.HibernateByUsing = []string{"/sbin/h"}
	m := &manager{inhibitors: newInhibitRegistry(), sleepCfg: &cfg}
	for _, tc := range []struct {
		v    sleepVerb
		want []string
	}{
		{sleepVerb{method: "Suspend", state: "mem"},
			[]string{"--system suspend --no-coordination --using=/sbin/s1 --using=/sbin/s2 mem"}},
		{sleepVerb{method: "HybridSleep", state: "hybrid"},
			[]string{"--system suspend --no-coordination --using=/sbin/h hybrid"}},
		{sleepVerb{method: "SuspendThenHibernate", state: sthState},
			[]string{"--system suspend --no-coordination --using=/sbin/s1 --using=/sbin/s2 mem",
				"--system suspend --no-coordination --using=/sbin/h disk"}},
	} {
		log := stubSlinitctl(t, 0)
		if err := m.sleep(tc.v); err != nil {
			t.Fatal(err)
		}
		if got := strings.Split(strings.TrimSpace(readArgs(log)), "\n"); !slices.Equal(got, tc.want) {
			t.Errorf("%s: PID 1 asked %q, want %q", tc.v.method, got, tc.want)
		}
	}
	log := stubSlinitctl(t, 0)
	m = &manager{inhibitors: newInhibitRegistry()}
	if err := m.sleep(sleepVerb{method: "Hibernate", state: "disk"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(readArgs(log)); got != "--system suspend --no-coordination disk" {
		t.Errorf("without programs PID 1 asked %q", got)
	}
}
