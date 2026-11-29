package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// idleWorld gives a test its own state directory and a clock it moves.
func idleWorld(t *testing.T) *time.Time {
	t.Helper()
	orig := stateRoot
	stateRoot = t.TempDir()
	t.Cleanup(func() { stateRoot = orig })
	if err := os.MkdirAll(filepath.Join(stateRoot, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	prev := idleNow
	idleNow = func() time.Time { return now }
	t.Cleanup(func() { idleNow = prev })
	return &now
}

func putSession(t *testing.T, rec SessionRecord) {
	t.Helper()
	if err := writeJSONAtomic(sessionFile(rec.ID), rec); err != nil {
		t.Fatal(err)
	}
}

// A graphical session's hint is stored now; it was accepted and dropped,
// so every IdleHint read false.
func TestSetIdleHintIsStored(t *testing.T) {
	now := idleWorld(t)
	fakeBus(t, map[dbus.Sender]uint32{":1.alice": 1000, ":1.bob": 1001})
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland"})
	m := &manager{inhibitors: newInhibitRegistry()}
	so := &sessionObject{m: m, id: "c1"}

	if idle, _ := m.sessionIdle(SessionRecord{ID: "c1", Type: "wayland"}, *now); idle {
		t.Fatal("a session that never reported is idle")
	}
	if err := so.SetIdleHint(":1.bob", true); err == nil {
		t.Error("another user set the hint")
	}
	if err := so.SetIdleHint(":1.alice", true); err != nil {
		t.Fatal(err)
	}
	went := *now
	*now = now.Add(time.Minute)
	idle, since := m.sessionIdle(SessionRecord{ID: "c1", Type: "wayland"}, *now)
	if !idle || !since.Equal(went) {
		t.Errorf("idle=%v since=%v, want true since %v", idle, since, went)
	}
	// A repeat is not a change: "since" stays when it went idle.
	if err := so.SetIdleHint(":1.alice", true); err != nil {
		t.Fatal(err)
	}
	if _, s := m.sessionIdle(SessionRecord{ID: "c1", Type: "wayland"}, *now); !s.Equal(went) {
		t.Errorf("a repeated hint moved IdleSinceHint to %v", s)
	}
}

// A text session's idleness is its terminal's; a hint set over it is
// refused, as systemd refuses it.
func TestSetIdleHintRefusedOnTextSession(t *testing.T) {
	idleWorld(t)
	fakeBus(t, map[dbus.Sender]uint32{":1.alice": 1000})
	putSession(t, SessionRecord{ID: "c2", UserID: 1000, Type: "tty", TTY: "tty3"})
	m := &manager{inhibitors: newInhibitRegistry()}
	err := (&sessionObject{m: m, id: "c2"}).SetIdleHint(":1.alice", true)
	if err == nil || err.Name != "org.freedesktop.DBus.Error.NotSupported" {
		t.Errorf("tty session: %v, want NotSupported", err)
	}
}

func TestTTYIdleFromAtime(t *testing.T) {
	tty := filepath.Join(t.TempDir(), "pts9")
	if err := os.WriteFile(tty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	used := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(tty, used, used); err != nil {
		t.Fatal(err)
	}
	if idle, _ := ttyIdle(tty, used.Add(4*time.Minute)); idle {
		t.Error("idle four minutes after the last keystroke")
	}
	idle, since := ttyIdle(tty, used.Add(time.Hour))
	if !idle || !since.Equal(used.Add(ttyIdleThreshold)) {
		t.Errorf("an hour later: idle=%v since=%v, want true since %v", idle, since, used.Add(ttyIdleThreshold))
	}
	if idle, _ := ttyIdle(filepath.Join(t.TempDir(), "gone"), used); idle {
		t.Error("a missing terminal reads as idle")
	}
}

// The machine is idle when every session is, since the latest went idle;
// with none at all, too; never under a block lock on idle.
func TestManagerIdleAggregates(t *testing.T) {
	now := idleWorld(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	if idle, _ := m.managerIdle(*now); !idle {
		t.Error("no sessions: not idle")
	}

	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland"})
	putSession(t, SessionRecord{ID: "c2", UserID: 1001, Type: "x11"})
	m.setIdleHint("c1", true)
	if idle, _ := m.managerIdle(*now); idle {
		t.Error("idle while c2 is busy")
	}
	*now = now.Add(time.Minute)
	m.setIdleHint("c2", true)
	idle, since := m.managerIdle(*now)
	if !idle || !since.Equal(*now) {
		t.Errorf("idle=%v since=%v, want true since c2 went idle at %v", idle, since, *now)
	}

	lock := addDirect(t, m.inhibitors, "idle", "block")
	if idle, _ := m.managerIdle(*now); idle {
		t.Error("idle under a block lock on idle")
	}
	lock.Close()
	waitUntil(t, 5*time.Second, "the idle lock to go", func() bool {
		idle, _ := m.managerIdle(*now)
		return idle
	})

	// A released session's hint goes with it.
	m.forgetIdle("c1")
	if _, ok := m.idle["c1"]; ok {
		t.Error("forgetIdle kept the hint")
	}
}

// IdleAction runs after IdleActionSec of idleness, and again only after
// another full IdleActionSec, as systemd's does.
func TestIdleActionDue(t *testing.T) {
	now := idleWorld(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland"})
	start := *now
	after := 10 * time.Minute

	if m.idleActionDue(now.Add(time.Hour), start, after) {
		t.Error("due while the session is busy")
	}
	m.setIdleHint("c1", true)
	if m.idleActionDue(now.Add(9*time.Minute), start, after) {
		t.Error("due after 9 of 10 minutes")
	}
	acted := now.Add(10 * time.Minute)
	if !m.idleActionDue(acted, start, after) {
		t.Fatal("not due after 10 minutes idle")
	}
	// Just acted: counting restarts from the action.
	if m.idleActionDue(acted.Add(time.Minute), acted, after) {
		t.Error("due again a minute after the action")
	}
	if !m.idleActionDue(acted.Add(after), acted, after) {
		t.Error("not due a full IdleActionSec after the action")
	}
}

// A no-session machine counts from when the daemon started.
func TestIdleActionDueWithNoSessions(t *testing.T) {
	now := idleWorld(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	if m.idleActionDue(now.Add(time.Minute), *now, 10*time.Minute) {
		t.Error("due a minute after start-up with nobody logged in")
	}
	if !m.idleActionDue(now.Add(10*time.Minute), *now, 10*time.Minute) {
		t.Error("not due 10 minutes after start-up with nobody logged in")
	}
}

// IdleAction is refused by a block lock on what it would do.
func TestIdleActionHonoursBlockLock(t *testing.T) {
	log := stubShutdown(t, 0)
	m := &manager{inhibitors: newInhibitRegistry()}
	lock := addDirect(t, m.inhibitors, "shutdown", "block")
	defer lock.Close()
	m.performIdleAction(actionPoweroff)
	time.Sleep(100 * time.Millisecond)
	if readArgs(log) != "" {
		t.Error("idle action powered off through a block lock on shutdown")
	}
}

func TestIdleActionConfig(t *testing.T) {
	c := defaultButtonConfig()
	if c.IdleAction != actionIgnore || c.IdleActionSec != 30*time.Minute {
		t.Errorf("defaults %q/%v, want ignore/30min as in systemd", c.IdleAction, c.IdleActionSec)
	}
	c.parse("[Login]\nIdleAction=suspend\nIdleActionSec=20min\n", "test")
	if c.IdleAction != actionSuspend || c.IdleActionSec != 20*time.Minute {
		t.Errorf("parsed %q/%v, want suspend/20min", c.IdleAction, c.IdleActionSec)
	}
	if len(c.Warnings) != 0 {
		t.Errorf("warnings: %v", c.Warnings)
	}
}

func TestListSessionsEx(t *testing.T) {
	idleWorld(t)
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, UserName: "alice", SeatID: "seat0",
		LeaderPID: 42, Type: "wayland", TTY: "tty2"})
	m := &manager{inhibitors: newInhibitRegistry()}
	m.setIdleHint("c1", true)
	got, err := m.ListSessionsEx()
	if err != nil || len(got) != 1 {
		t.Fatalf("%v, %v", got, err)
	}
	s := got[0]
	if s.ID != "c1" || s.UID != 1000 || s.UserName != "alice" || s.SeatID != "seat0" ||
		s.LeaderPID != 42 || s.Class != "user" || s.TTY != "tty2" || !s.Idle || s.Path != sessionPath("c1") {
		t.Errorf("entry %+v", s)
	}
	if sig := dbus.SignatureOf(got).String(); sig != "a(sussussbto)" {
		t.Errorf("signature %s, want systemd's a(sussussbto)", sig)
	}
}

// A background session (a cron job's, say) has nobody to be idle and
// does not hold the machine awake.
func TestBackgroundSessionDoesNotBlockIdle(t *testing.T) {
	now := idleWorld(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	putSession(t, SessionRecord{ID: "c1", UserID: 0, Class: "background"})
	if idle, _ := m.managerIdle(*now); !idle {
		t.Error("a background session kept the machine from idling")
	}
	putSession(t, SessionRecord{ID: "c2", UserID: 1000, Type: "wayland"})
	if idle, _ := m.managerIdle(*now); idle {
		t.Error("a busy user session did not keep it awake")
	}
}

func TestStopIdleSession(t *testing.T) {
	now := idleWorld(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland"})
	putSession(t, SessionRecord{ID: "c2", UserID: 1001, Type: "wayland"})
	putSession(t, SessionRecord{ID: "c3", UserID: 102, Type: "wayland", Class: "greeter"})
	m.setIdleHint("c1", true)
	m.setIdleHint("c3", true)
	recs := loadSessionRecords()
	if got := m.idleSessionsToStop(recs, now.Add(10*time.Minute), time.Hour); len(got) != 0 {
		t.Errorf("stopped before the hour: %v", got)
	}
	got := m.idleSessionsToStop(recs, now.Add(2*time.Hour), time.Hour)
	if len(got) != 1 || got[0] != "c1" {
		t.Errorf("stopped %v, want only the idle user session c1 (c2 busy, c3 a greeter)", got)
	}

	c := defaultButtonConfig()
	c.parse("[Login]\nStopIdleSessionSec=1h\n", "t")
	if c.StopIdleSession != time.Hour {
		t.Errorf("parsed %v", c.StopIdleSession)
	}
	c.parse("[Login]\nStopIdleSessionSec=infinity\n", "t")
	if c.StopIdleSession != 0 || len(c.Warnings) != 0 {
		t.Errorf("infinity: %v %v", c.StopIdleSession, c.Warnings)
	}
}

// CanIdle and CanLock follow systemd's session classes, and the session
// object reports them with TimestampMonotonic and LeaderPIDFDId.
func TestSessionCapabilityProps(t *testing.T) {
	v := sessionPropValues(SessionRecord{ID: "c1", Class: "greeter", LeaderPID: uint32(os.Getpid()),
		CreatedAt: time.Now().Add(-time.Minute).Format(time.RFC3339)})
	if v["CanIdle"] != true || v["CanLock"] != false {
		t.Errorf("greeter: CanIdle=%v CanLock=%v, want true false", v["CanIdle"], v["CanLock"])
	}
	if mono, _ := v["TimestampMonotonic"].(uint64); mono == 0 {
		t.Error("TimestampMonotonic is 0 for a session a minute old")
	}
	if _, ok := v["LeaderPIDFDId"].(uint64); !ok {
		t.Error("LeaderPIDFDId missing or not a uint64")
	}
	b := sessionPropValues(SessionRecord{ID: "c2", Class: "background"})
	if b["CanIdle"] != false || b["CanLock"] != false {
		t.Errorf("background: %v %v", b["CanIdle"], b["CanLock"])
	}
	if u := sessionPropValues(SessionRecord{ID: "c3"}); u["CanLock"] != true {
		t.Error("a user session cannot lock")
	}
}
