package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"
)

// noVTWorld is a daemon that has just started on a machine without VTs,
// with a foreground VT all the same, as a container sees its host's.
func noVTWorld(t *testing.T) *manager {
	t.Helper()
	m, _, _ := lingerUserWorld(t, 0)
	origVTs, origFront, origVT := seatHasVTs, seatFront.Load(), currentVT.Load()
	seatHasVTs = func(string) bool { return false }
	currentVT.Store(2)
	t.Cleanup(func() { seatHasVTs = origVTs; seatFront.Store(origFront); currentVT.Store(origVT) })
	seatFront.Store(nil)
	m.ensureSeat("seat0")
	return m
}

// open is what CreateSession does for a session on seat0.
func openOnSeat(t *testing.T, m *manager, id string, uid uint32) SessionRecord {
	t.Helper()
	rec := SessionRecord{ID: id, UserID: uid, SeatID: "seat0", Type: "x11", Class: "user"}
	sessionMu.Lock()
	defer sessionMu.Unlock()
	putSession(t, rec)
	m.openedInFront(rec)
	m.exportSessionObject(rec)
	m.refreshActiveLocked()
	return rec
}

func wantFront(t *testing.T, m *manager, when, front string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		m.mu.RLock()
		props := m.sessionProps[id]
		m.mu.RUnlock()
		v, err := props.Get(sessionIface, "Active")
		if err != nil || v.Value() != (id == front) {
			t.Errorf("%s: session %s Active=%v (%v)", when, id, v, err)
		}
	}
	m.mu.RLock()
	seat := m.seatProps["seat0"]
	m.mu.RUnlock()
	v, _ := seat.Get(seatIface, "ActiveSession")
	if got := v.Value().(SessionRef).ID; got != front {
		t.Errorf("%s: Seat.ActiveSession=%q, want %q", when, got, front)
	}
	b, _ := os.ReadFile(compatSeatFile("seat0"))
	if has := strings.Contains(string(b), "\nACTIVE="+front+"\n"); has != (front != "") || front == "" && strings.Contains(string(b), "\nACTIVE=") {
		t.Errorf("%s: want ACTIVE=%q in the seat's record:\n%s", when, front, b)
	}
}

// On a seat without VTs every session was active at once, and the seat had
// no active one; in systemd and elogind the last to open is, until
// ActivateSession brings another to the front or it ends.
func TestSeatWithoutVTsHasOneInFront(t *testing.T) {
	m := noVTWorld(t)
	loadSeatFront()
	c1 := openOnSeat(t, m, "c1", 990)
	wantFront(t, m, "one session", "c1", "c1")
	openOnSeat(t, m, "c2", 1000)
	wantFront(t, m, "a second", "c2", "c1", "c2")

	if err := m.activateSession(c1); err != nil {
		t.Fatal(err)
	}
	wantFront(t, m, "c1 activated", "c1", "c1", "c2")

	// A daemon started now goes on from there.
	seatFront.Store(nil)
	loadSeatFront()
	wantFront(t, m, "after a restart", "c1", "c1", "c2")

	if err := m.releaseSession("c1"); err != nil {
		t.Fatal(err)
	}
	wantFront(t, m, "c1 ended", "", "c2")
	if err := m.activateSession(c1); err != nil {
		t.Fatal(err)
	}
	wantFront(t, m, "an ended one activated", "", "c2")
	if got := *seatFront.Load(); got != "" {
		t.Errorf("%s, which has ended, is in front", got)
	}
}

// Without a usable record of the seat, the newest session is in front.
func TestLoadSeatFront(t *testing.T) {
	noVTWorld(t)
	for _, tc := range []struct{ seat, want string }{
		{"", "c10"},
		{"IS_SEAT0=1\nACTIVE=c9\nACTIVE_UID=0\n", "c9"},
		{"ACTIVE=c4\n", "c10"},
		{"ACTIVE=c11\n", "c10"}, // not on the seat
	} {
		for _, id := range []string{"c10", "c9"} {
			putSession(t, SessionRecord{ID: id, UserID: 1000, SeatID: "seat0"})
		}
		putSession(t, SessionRecord{ID: "c11", UserID: 1000})
		if err := os.MkdirAll(filepath.Dir(compatSeatFile("seat0")), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(compatSeatFile("seat0"), []byte(tc.seat), 0o644); err != nil {
			t.Fatal(err)
		}
		loadSeatFront()
		if got := *seatFront.Load(); got != tc.want {
			t.Errorf("record %q: %s in front, want %s", tc.seat, got, tc.want)
		}
	}
}

func TestStepFront(t *testing.T) {
	orig := seatFront.Load()
	t.Cleanup(func() { seatFront.Store(orig) })
	recs := []SessionRecord{{ID: "c1", SeatID: "seat0"}, {ID: "c2"}, {ID: "c3", SeatID: "seat0"}, {ID: "c4", SeatID: "seat0"}}
	for _, tc := range []struct {
		n              int
		front, fwd, bk string
	}{{4, "c1", "c3", "c4"}, {4, "c3", "c4", "c1"}, {4, "c4", "c1", "c3"}, {4, "", "c1", "c4"}, {1, "c1", "", ""}, {1, "", "c1", "c1"}} {
		seatFront.Store(&tc.front)
		fwd, _ := stepFront(recs[:tc.n], "seat0", true)
		bk, _ := stepFront(recs[:tc.n], "seat0", false)
		if fwd.ID != tc.fwd || bk.ID != tc.bk {
			t.Errorf("%d sessions, %q in front: next %q, previous %q, want %q, %q", tc.n, tc.front, fwd.ID, bk.ID, tc.fwd, tc.bk)
		}
	}
}

// The devices of a session follow it to the back on such a seat too.
func TestDevicesFollowTheFrontWithoutVTs(t *testing.T) {
	orig := seatFront.Load()
	t.Cleanup(func() { seatFront.Store(orig) })
	front := "c1"
	seatFront.Store(&front)
	if !vtIsFront("c1", 0) || vtIsFront("c2", 0) {
		t.Error("a session without a VT is not judged by who is in front")
	}
}

// What the session in front may do is not for the ones behind it.
func TestOnlyTheFrontSessionActsForTheSeat(t *testing.T) {
	m := noVTWorld(t)
	loadSeatFront()
	fakeBus(t, map[dbus.Sender]uint32{":1.alice": 1000})
	dev := fakeSysfs(t)
	openOnSeat(t, m, "c1", 1000)
	openOnSeat(t, m, "c2", 1000)
	for id, want := range map[string]bool{"c1": false, "c2": true} {
		if err := (&sessionObject{m: m, id: id}).SetBrightness(":1.alice", dbus.Message{}, "backlight", "panel", 7); (err == nil) != want {
			t.Errorf("SetBrightness from %s: %v, want allowed=%v", id, err, want)
		}
	}
	if got := brightnessNow(t, dev); got != "7" {
		t.Errorf("brightness %s", got)
	}
}

// Without polkit, power still takes a foreground the kernel vouches for.
func TestNoPowerFromAFrontWithoutVT(t *testing.T) {
	m := noVTWorld(t)
	loadSeatFront()
	origPID, origSession := senderProc, sessionOfProc
	t.Cleanup(func() { senderProc, sessionOfProc = origPID, origSession })
	senderProc = func(*manager, dbus.Sender) (callerProc, error) { return callerProc{pid: 4242}, nil }
	sessionOfProc = func(callerProc) string { return "c1" }
	openOnSeat(t, m, "c1", 1000)
	if id, why := m.callerActiveLocalSession(":1.alice", 1000); id != "" || why != "foreground VT unknown" {
		t.Errorf("granted to %q (%s)", id, why)
	}
}

// CreateSession itself puts the session it makes in front.
func TestCreateSessionComesToTheFront(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t) // in a process of its own: the seams need no restoring
	seatHasVTs = func(string) bool { return false }
	seatKnown = func(string) bool { return true }
	loadSeatFront()
	for range 2 {
		id, _, _, _, _, _, _, _, derr := m.CreateSession(root, 0, nsLeader(t),
			"sddm", "x11", "user", "", "seat0", 0, "", ":0", false, "", "", nil)
		if derr != nil {
			t.Fatal(derr)
		}
		if got := *seatFront.Load(); got != id {
			t.Errorf("session %s opened, %q is in front", id, got)
		}
	}
}
