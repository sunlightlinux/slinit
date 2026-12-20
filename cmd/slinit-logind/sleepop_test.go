package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// SleepOperation= (systemd 256) names the sleeps the "sleep" action and
// Manager.Sleep may pick, tried in systemd's fixed order
// (suspend-then-hibernate, hybrid-sleep, suspend, hibernate), the first
// the machine supports winning. Sleep always suspended before.

func TestSleepOperationParse(t *testing.T) {
	c := defaultButtonConfig()
	c.parse("[Login]\nSleepOperation=hibernate suspend bogus sleep poweroff\n", "l.conf")
	if want := []buttonAction{actionSuspend, actionHibernate}; !slices.Equal(c.SleepOperation, want) {
		t.Errorf("SleepOperation = %v, want %v (in systemd's order)", c.SleepOperation, want)
	}
	if n := len(c.Warnings); n != 3 {
		t.Errorf("%d warnings for bogus, sleep and poweroff, want 3: %q", n, c.Warnings)
	}

	// A later assignment replaces; an empty one, or one with nothing
	// usable, is the default again.
	c = defaultButtonConfig()
	c.parse("[Login]\nSleepOperation=hibernate\nSleepOperation=hybrid-sleep\n", "l.conf")
	if want := []buttonAction{actionHybridSleep}; !slices.Equal(c.SleepOperation, want) {
		t.Errorf("SleepOperation = %v, want %v", c.SleepOperation, want)
	}
	for _, v := range []string{"", "bogus"} {
		c = defaultButtonConfig()
		c.parse("[Login]\nSleepOperation=hibernate\nSleepOperation="+v+"\n", "l.conf")
		if got := c.sleepOperations(); !slices.Equal(got, []buttonAction{actionSuspend}) {
			t.Errorf("SleepOperation=%q: %v, want the default", v, got)
		}
	}
}

// sleepProbe makes the kernel offer exactly the states given.
func sleepProbe(t *testing.T, states ...string) {
	t.Helper()
	prev := probeSleep
	probeSleep = func(s string) string {
		if slices.Contains(states, s) {
			return "yes"
		}
		return "na"
	}
	t.Cleanup(func() { probeSleep = prev })
}

func sleepOpManager(t *testing.T, ops string) *manager {
	t.Helper()
	m := usersBus(t)
	c := defaultButtonConfig()
	c.parse("[Login]\nSleepOperation="+ops+"\n", "l.conf")
	m.buttons = c
	return m
}

func TestSleepPicksFirstSupportedInSystemdOrder(t *testing.T) {
	m := sleepOpManager(t, "hibernate suspend")

	sleepProbe(t, "mem", "disk")
	log := stubSlinitctl(t, 0)
	if err := m.Sleep(root, dbus.Message{}, 0); err != nil {
		t.Fatal(err)
	}
	if got := readArgs(log); !strings.Contains(got, " mem") {
		t.Errorf("suspend and hibernate both supported, Sleep did %q, want a suspend (fixed order)", got)
	}

	sleepProbe(t, "disk") // no suspend here
	log = stubSlinitctl(t, 0)
	if got, _ := m.CanSleep(root); got != "yes" {
		t.Errorf("CanSleep = %q with hibernate supported", got)
	}
	if err := m.Sleep(root, dbus.Message{}, 0); err != nil {
		t.Fatal(err)
	}
	if got := readArgs(log); !strings.Contains(got, " disk") {
		t.Errorf("only hibernate supported, Sleep did %q, want a hibernate", got)
	}
}

func TestSleepNoneSupported(t *testing.T) {
	m := sleepOpManager(t, "hibernate")
	sleepProbe(t, "mem")
	log := stubSlinitctl(t, 0)
	if got, _ := m.CanSleep(root); got != "na" {
		t.Errorf("CanSleep = %q with no configured operation supported, want na", got)
	}
	err := m.Sleep(root, dbus.Message{}, 0)
	if err == nil || err.Name != "org.freedesktop.login1.SleepVerbNotSupported" {
		t.Errorf("Sleep: %v, want SleepVerbNotSupported", err)
	}
	if readArgs(log) != "" {
		t.Error("an unsupported Sleep reached PID 1")
	}
}

// SleepOperation reports the configuration, as systemd's: what the
// "sleep" action may pick, in the order it tries them.
func TestSleepOperationProperty(t *testing.T) {
	m := sleepOpManager(t, "hibernate suspend-then-hibernate")
	v, err := (&managerProperties{m: m}).Get(iface, "SleepOperation")
	if err != nil {
		t.Fatal(err)
	}
	if got := v.Value().([]string); !slices.Equal(got, []string{"suspend-then-hibernate", "hibernate"}) {
		t.Errorf("SleepOperation = %v", got)
	}
}

// The "sleep" action, and kexec and soft-reboot, are handler actions as
// in systemd; factory-reset still is not, and says so.
func TestNewHandlerActions(t *testing.T) {
	c := defaultButtonConfig()
	c.parse("[Login]\nHandleLidSwitch=sleep\nHandlePowerKey=kexec\nHandleRebootKey=soft-reboot\nHandleSuspendKey=factory-reset\n", "l.conf")
	if c.LidSwitch != actionSleep || c.PowerKey != actionKexec || c.RebootKey != actionSoftReboot {
		t.Errorf("parsed lid %q power %q reboot %q", c.LidSwitch, c.PowerKey, c.RebootKey)
	}
	if c.SuspendKey != actionIgnore || len(c.Warnings) != 1 || !strings.Contains(c.Warnings[0], "factory-reset") {
		t.Errorf("factory-reset: key %q, warnings %q", c.SuspendKey, c.Warnings)
	}
	for a, class := range map[buttonAction]string{actionSleep: "sleep", actionKexec: "shutdown", actionSoftReboot: "shutdown"} {
		if got := actionInhibitClass(a); got != class {
			t.Errorf("%s is held back by %q locks, want %q", a, got, class)
		}
	}
}

func TestLidSleepActionSuspends(t *testing.T) {
	sleepProbe(t, "mem", "disk")
	cfg := defaultButtonConfig()
	cfg.LidSwitch = actionSleep
	cfg.LidSwitchExternalPower = actionSleep
	cfg.HoldoffTimeout = 0
	w, log := watcherWithStub(t, cfg)
	w.handle(evSW, swLID, 1)
	if got := calls(t, log); !strings.Contains(got, "suspend --no-coordination mem") {
		t.Errorf("HandleLidSwitch=sleep did %q, want a suspend", got)
	}
}

func TestKexecAndSoftRebootActions(t *testing.T) {
	for a, flag := range map[buttonAction]string{actionKexec: "-k", actionSoftReboot: "-s"} {
		t.Run(string(a), func(t *testing.T) {
			log := stubShutdown(t, 0)
			m := &manager{inhibitors: newInhibitRegistry()}
			if err := m.doAction(a); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, 5*time.Second, "slinit-shutdown to run", func() bool { return readArgs(log) != "" })
			if got := strings.TrimSpace(readArgs(log)); got != flag {
				t.Errorf("slinit-shutdown got %q, want %q", got, flag)
			}
		})
	}
}

// A user's Sleep is authorized as the operation it performs: with
// SleepOperation=hibernate, polkit is asked about hibernate, not
// suspend, as systemd's method_do_shutdown_or_sleep asks about the
// selected action.
func TestUserSleepAuthorizedAsTheSelectedOperation(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
	a := w.caller(":1.a", 1000, 10, "c2")
	c := defaultButtonConfig()
	c.parse("[Login]\nSleepOperation=hibernate\n", "l.conf")
	w.m.buttons = c
	sleepProbe(t, "mem", "disk")
	f := w.polkitd(func(string) (bool, bool, error) { return false, false, nil })
	if err := w.m.Sleep(a, dbus.Message{}, 0); !denied(err) {
		t.Fatalf("Sleep: %v, want the refusal polkit gave", err)
	}
	if len(f.asked) != 1 || f.asked[0] != "org.freedesktop.login1.hibernate" {
		t.Errorf("polkit asked %v, want org.freedesktop.login1.hibernate", f.asked)
	}
}

// A sleep the machine cannot do is refused before anyone is told of it or
// asked for a password, as systemd's method_do_shutdown_or_sleep does.
// The request went as far as PID 1: lockers were sent PrepareForSleep and
// locked the screen for a sleep that then failed.
func TestUnsupportedSleepRefusedAtOnce(t *testing.T) {
	const unsupported = "org.freedesktop.login1.SleepVerbNotSupported"
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
	desk := w.caller(":1.desk", 1000, 10, "c2")
	f := w.polkitd(func(string) (bool, bool, error) { return true, false, nil })
	sleepProbe(t, "mem")
	log := stubSlinitctl(t, 0)
	for name, call := range map[string]func() *dbus.Error{
		"Hibernate":            func() *dbus.Error { return w.m.Hibernate(desk, dbus.Message{}, true) },
		"HybridSleepWithFlags": func() *dbus.Error { return w.m.HybridSleepWithFlags(desk, dbus.Message{}, 0) },
		"SuspendThenHibernate": func() *dbus.Error { return w.m.SuspendThenHibernate(desk, dbus.Message{}, false) },
	} {
		if err := call(); err == nil || err.Name != unsupported {
			t.Errorf("%s on a machine that only suspends: %v, want SleepVerbNotSupported", name, err)
		}
	}
	if got := readArgs(log); got != "" {
		t.Errorf("PID 1 was asked: %q", got)
	}
	if len(f.asked) != 0 {
		t.Errorf("polkitd was asked %v", f.asked)
	}
	if err := w.m.Suspend(desk, dbus.Message{}, false); err != nil {
		t.Errorf("Suspend, which it can do: %v", err)
	}

	// HibernateByUsing= names programs that do it whatever the kernel
	// says.
	cfg := defaultSleepConfig()
	cfg.HibernateByUsing = []string{"/sbin/h"}
	w.m.sleepCfg = &cfg
	if err := w.m.Hibernate(desk, dbus.Message{}, false); err != nil {
		t.Errorf("Hibernate with HibernateByUsing=: %v", err)
	}
}

// A key, the lid or IdleAction= asking for a sleep the machine cannot do
// suspends instead, as systemd's handle_action_sleep_execute: a laptop
// with HandleLidSwitch=hibernate and no way to hibernate stayed awake in
// its bag.
func TestUnsupportedSleepActionSuspends(t *testing.T) {
	for _, a := range []buttonAction{actionHibernate, actionHybridSleep, actionSuspendThenHibernate} {
		sleepProbe(t, "mem")
		log := stubSlinitctl(t, 0)
		m := &manager{inhibitors: newInhibitRegistry()}
		if err := m.doAction(a); err != nil {
			t.Errorf("%s: %v", a, err)
		}
		if got := strings.TrimSpace(readArgs(log)); !strings.HasSuffix(got, " mem") || strings.Contains(got, "\n") {
			t.Errorf("%s: PID 1 asked %q, want one suspend", a, got)
		}

		sleepProbe(t) // not even that
		log = stubSlinitctl(t, 0)
		if err := m.doAction(a); err == nil || err.Name != "org.freedesktop.login1.SleepVerbNotSupported" {
			t.Errorf("%s with no sleep at all: %v, want SleepVerbNotSupported", a, err)
		}
		if got := readArgs(log); got != "" {
			t.Errorf("%s with no sleep at all: PID 1 asked %q", a, got)
		}
	}
}
