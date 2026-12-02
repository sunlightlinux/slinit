package main

import (
	"errors"
	"strings"
	"testing"
)

// SessionsMax= and InhibitorsMax= are read as systemd's
// config_parse_uint64: a non-negative decimal; anything else keeps the
// default and says so.
func TestSessionsInhibitorsMaxParse(t *testing.T) {
	c := defaultButtonConfig()
	if c.SessionsMax != 8192 || c.InhibitorsMax != 8192 {
		t.Fatalf("defaults %d %d, want systemd's 8192", c.SessionsMax, c.InhibitorsMax)
	}
	c.parse("[Login]\nSessionsMax=100\nInhibitorsMax=0\n", "t")
	if c.SessionsMax != 100 || c.InhibitorsMax != 0 || len(c.Warnings) != 0 {
		t.Errorf("parsed %d %d, warnings %v", c.SessionsMax, c.InhibitorsMax, c.Warnings)
	}
	for _, bad := range []string{"-1", "1e3", "12k", "18446744073709551616", "", "0x10", "+5"} {
		c := defaultButtonConfig()
		c.parse("[Login]\nSessionsMax="+bad+"\nInhibitorsMax="+bad+"\n", "t")
		if c.SessionsMax != 8192 || c.InhibitorsMax != 8192 || len(c.Warnings) != 2 {
			t.Errorf("%q: %d %d, warnings %v", bad, c.SessionsMax, c.InhibitorsMax, c.Warnings)
		}
	}
}

// A session past SessionsMax is refused with systemd's error, before
// any id is used or anything made; the count is the sessions held.
func TestCreateSessionRefusedPastSessionsMax(t *testing.T) {
	m := usersBus(t) // session c1 of uid 1000
	cfg := defaultButtonConfig()
	cfg.SessionsMax = 1
	m.buttons = cfg
	leader := liveChild(t)

	_, _, _, _, _, _, _, _, err := m.CreateSession(root, 1001, leader, "login", "tty", "user", "", "", 0, "", "", false, "", "", nil)
	if err == nil || err.Name != "org.freedesktop.DBus.Error.LimitsExceeded" {
		t.Fatalf("CreateSession past SessionsMax=1: %v, want LimitsExceeded", err)
	}
	if msg, _ := err.Body[0].(string); !strings.Contains(msg, "Maximum number of sessions (1) reached") {
		t.Errorf("message %q", msg)
	}
	if fileExists(sessionFile("c2")) {
		t.Error("a refused call made a session")
	}
	// A busy leader is still told it is busy, as systemd checks that
	// first: pam_slinit.so treats SessionBusy as nothing to open.
	withSession(t, "c9", 1000)
	writeJSONAtomic(sessionFile("c9"), SessionRecord{ID: "c9", UserID: 1000, LeaderPID: leader})
	_, _, _, _, _, _, _, _, err = m.CreateSession(root, 1000, leader, "su", "tty", "user", "", "", 0, "", "", false, "", "", nil)
	if err == nil || err.Name != "org.freedesktop.login1.SessionBusy" {
		t.Errorf("busy leader past the limit: %v, want SessionBusy", err)
	}
}

// Over Varlink the refusal is io.systemd.Login.TooManySessions, which
// the interface description now lists.
func TestVarlinkCreateSessionTooMany(t *testing.T) {
	m, path := vlRootManager(t)
	cfg := defaultButtonConfig()
	cfg.SessionsMax = 0
	m.buttons = cfg
	v := vlDial(t, path)
	_, e := v.call("io.systemd.Login.CreateSession",
		map[string]any{"UID": 1001, "PID": liveChild(t), "Type": "tty", "Class": "user"})
	if e != "io.systemd.Login.TooManySessions" {
		t.Errorf("CreateSession with SessionsMax=0: %q, want TooManySessions", e)
	}
	if !strings.Contains(varlinkInterfaces["io.systemd.Login"], "error TooManySessions ()") {
		t.Error("TooManySessions missing from the interface description")
	}
}

// InhibitorsMax= caps the registry; the property reports the cap in
// force, which the descriptor ceiling may lower further.
func TestInhibitorsMaxConfigured(t *testing.T) {
	m := &manager{inhibitors: newInhibitRegistry()}
	p := &managerProperties{m: m}
	get := func(name string) uint64 {
		v, err := p.Get("", name)
		if err != nil {
			t.Fatalf("Get(%s): %v", name, err)
		}
		return v.Value().(uint64)
	}
	if got := get("InhibitorsMax"); got != 8192 {
		t.Errorf("InhibitorsMax default %d", got)
	}
	m.inhibitors.setMax(2)
	if got := get("InhibitorsMax"); got != 2 {
		t.Errorf("InhibitorsMax=2 reported as %d", got)
	}
	for i := 0; i < 2; i++ {
		c, _, err := m.inhibitors.add("sleep", "w", "y", "delay", 1000, 1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
	}
	_, _, err := m.inhibitors.add("sleep", "w", "y", "delay", 1000, 1)
	if !errors.Is(err, errTooManyInhibitors) || !strings.Contains(err.Error(), "(2)") {
		t.Errorf("third lock: %v", err)
	}

	old := inhibitorsFDCap
	inhibitorsFDCap = 1
	t.Cleanup(func() { inhibitorsFDCap = old })
	if got := get("InhibitorsMax"); got != 1 {
		t.Errorf("InhibitorsMax under a descriptor ceiling of 1: %d", got)
	}

	cfg := defaultButtonConfig()
	cfg.SessionsMax = 7
	m.buttons = cfg
	if got := get("SessionsMax"); got != 7 {
		t.Errorf("SessionsMax=7 reported as %d", got)
	}
}
