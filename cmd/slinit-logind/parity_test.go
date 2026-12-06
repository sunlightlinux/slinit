package main

import (
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// KEY_POWER2 is a power key, as in systemd's logind-button.c.
func TestPower2KeyIsThePowerKey(t *testing.T) {
	cfg := defaultButtonConfig()
	cfg.PowerKey = actionSuspend
	w, log := watcherWithStub(t, cfg)
	w.handle(evKey, 0x164, 1)
	if got := calls(t, log); !strings.Contains(got, "suspend --no-coordination mem") {
		t.Errorf("KEY_POWER2 did not run HandlePowerKey=; invocations %q", got)
	}
}

func sentContaining(s *sink, sub string) bool {
	for _, l := range s.sent() {
		if strings.Contains(l, sub) {
			return true
		}
	}
	return false
}

func waitSent(t *testing.T, s *sink, sub string) {
	t.Helper()
	waitUntil(t, 2*time.Second, "a signal with "+sub, func() bool { return sentContaining(s, sub) })
}

// BlockInhibited, BlockWeakInhibited, DelayInhibited and
// NCurrentInhibitors emit PropertiesChanged as a lock is taken and let
// go, as systemd's do; they were declared as changing without notice.
func TestInhibitorPropertiesEmitChanges(t *testing.T) {
	s := &sink{}
	m := emitTestManager(t, s)
	m.inhibitors = newInhibitRegistry()
	m.watchInhibitors()

	for mode, prop := range map[string]string{
		"block": "BlockInhibited", "block-weak": "BlockWeakInhibited", "delay": "DelayInhibited",
	} {
		c, _, err := m.inhibitors.add("sleep", "x", "y", mode, 0, 1)
		if err != nil {
			t.Fatal(err)
		}
		waitSent(t, s, prop+`:"sleep" NCurrentInhibitors:@t 1]`)
		c.Close()
		waitSent(t, s, prop+`:"" NCurrentInhibitors:@t 0]`)
	}
	for _, p := range []string{"BlockInhibited", "BlockWeakInhibited", "DelayInhibited", "NCurrentInhibitors"} {
		for _, mp := range managerPropSpec {
			if mp.Name == p && mp.Emit != "true" {
				t.Errorf("%s: EmitsChangedSignal %q, want true", p, mp.Emit)
			}
		}
	}
}

// The watcher announces the lid's state as it changes, and LidClosed
// reads what the watcher saw.
func TestLidClosedEmitsChanges(t *testing.T) {
	s := &sink{}
	m := emitTestManager(t, s)
	m.inhibitors = newInhibitRegistry()
	cfg := defaultButtonConfig()
	cfg.LidSwitch = actionLock
	cfg.HoldoffTimeout = 0
	w := newButtonWatcher(m, cfg)
	m.lidWatcher.Store(w)

	w.handle(evSW, swLID, 1)
	waitSent(t, s, "LidClosed:true")
	v, err := (&managerProperties{m: m}).Get(iface, "LidClosed")
	if err != nil || v.Value() != true {
		t.Errorf("LidClosed = %v (%v) with the lid shut", v, err)
	}
	w.handle(evSW, swLID, 0)
	waitSent(t, s, "LidClosed:false")
}

// Properties.Set on a session's LockedHint and IdleHint carries the
// same owner check as SetLockedHint and SetIdleHint: another user is
// refused. (The audit's claim that it bypassed them was checked here.)
func TestSessionHintSetChecksTheCaller(t *testing.T) {
	m := usersBus(t)
	pw := &propsWrapper{m: m, session: "c1", primary: sessionIface}
	for _, p := range []string{"LockedHint", "IdleHint"} {
		if err := pw.Set(bob, "", p, dbus.MakeVariant(true)); !denied(err) {
			t.Errorf("Set %s on another user's session: %v, want AccessDenied", p, err)
		}
	}
}
