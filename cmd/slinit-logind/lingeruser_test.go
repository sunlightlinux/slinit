package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// userSignals records the UserNew and UserRemoved signals a manager
// sends, in order.
type userSignals struct {
	mu   sync.Mutex
	seen []string
}

func (s *userSignals) get() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

// lingerUserWorld is a manager exporting objects on a bus of its own,
// with its own state, compat, linger and runtime directories, a
// UserStopDelaySec of delay, alice (1000) in the password database, and
// its User signals recorded.
func lingerUserWorld(t *testing.T, delay time.Duration) (*manager, objectLookup, *userSignals) {
	t.Helper()
	origState, origCompat, origLinger, origRT, origPW := stateRoot, compatRoot, lingerDirs, userRuntimeRoot, passwdPath
	stateRoot, compatRoot, lingerDirs, userRuntimeRoot = t.TempDir(), t.TempDir(), []string{t.TempDir()}, t.TempDir()
	passwd := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(passwd, []byte("root:x:0:0::/root:/bin/sh\nalice:x:1000:1000::/home/alice:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	passwdPath = passwd
	t.Cleanup(func() {
		stateRoot, compatRoot, lingerDirs, userRuntimeRoot, passwdPath = origState, origCompat, origLinger, origRT, origPW
	})
	for _, d := range []string{"sessions", "users"} {
		if err := os.MkdirAll(filepath.Join(stateRoot, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	recordCtl(t)
	m, h := exportBus(t)
	cfg := defaultButtonConfig()
	cfg.UserStopDelay = delay
	m.buttons = cfg
	sig := &userSignals{}
	e := newBusEmitter(func(_ dbus.ObjectPath, name string, values ...any) error {
		if strings.HasSuffix(name, ".UserNew") || strings.HasSuffix(name, ".UserRemoved") {
			sig.mu.Lock()
			sig.seen = append(sig.seen, name[strings.LastIndexByte(name, '.')+1:])
			sig.mu.Unlock()
		}
		return nil
	}, 64, func(string, ...any) {})
	m.emitOnce.Do(func() { m.emitter = e })
	t.Cleanup(func() { m.userMgrs.inflight.Wait() })
	return m, h, sig
}

func compatUserState(t *testing.T, uid uint32) string {
	t.Helper()
	b, err := os.ReadFile(compatUserFile(uid))
	if err != nil {
		return "(no file)"
	}
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "STATE="); ok {
			return v
		}
	}
	return "(no STATE)"
}

func linger(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(lingerDirs[0], name), nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func listUIDs(t *testing.T, m *manager) []uint32 {
	t.Helper()
	us, err := m.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	var out []uint32
	for _, u := range us {
		out = append(out, u.UID)
	}
	return out
}

// A lingering user who is not logged in was invisible: no User object,
// no ListUsers entry, no /run/systemd/users record, though their service
// manager ran. systemd-logind adds every lingering user at startup
// (manager_enumerate_linger_users) and keeps them past their last
// logout, in state "lingering".
func TestLingeringUserExistsWithoutSession(t *testing.T) {
	m, h, sig := lingerUserWorld(t, 0)
	linger(t, "alice")
	m.startLingerUserManager(1000, "alice")

	if got := listUIDs(t, m); !slices.Equal(got, []uint32{1000}) {
		t.Fatalf("ListUsers %v, want the lingering user 1000", got)
	}
	if _, err := m.GetUser(1000); err != nil {
		t.Errorf("GetUser(1000): %v", err)
	}
	if s := userProp(t, h, 1000, "State"); s != "lingering" {
		t.Errorf("User.State=%v, want lingering", s)
	}
	if l := userProp(t, h, 1000, "Linger"); l != true {
		t.Errorf("User.Linger=%v", l)
	}
	if s := compatUserState(t, 1000); s != "lingering" {
		t.Errorf("/run/systemd/users/1000 STATE=%s, want lingering", s)
	}
	if b, _ := os.ReadFile(compatUserFile(1000)); strings.Contains(string(b), "SESSIONS=") {
		t.Errorf("record of a user with no session lists sessions:\n%s", b)
	}
	waitUntil(t, 5*time.Second, "UserNew", func() bool { return slices.Equal(sig.get(), []string{"UserNew"}) })

	// Logged in: online. Logged out again: lingering, and no UserRemoved.
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, UserName: "alice", Class: "user"})
	sessionMu.Lock()
	m.refreshActiveLocked()
	sessionMu.Unlock()
	if s := userProp(t, h, 1000, "State"); s != "online" && s != "active" {
		t.Errorf("logged in: User.State=%v", s)
	}
	if err := m.releaseSession("c1"); err != nil {
		t.Fatal(err)
	}
	if got := listUIDs(t, m); !slices.Equal(got, []uint32{1000}) {
		t.Errorf("after the last logout ListUsers %v, want the lingering user", got)
	}
	if s := userProp(t, h, 1000, "State"); s != "lingering" {
		t.Errorf("after the last logout User.State=%v, want lingering", s)
	}
	if s := compatUserState(t, 1000); s != "lingering" {
		t.Errorf("after the last logout STATE=%s, want lingering", s)
	}

	// disable-linger with no session and UserStopDelaySec=0: gone now.
	fakeBus(t, map[dbus.Sender]uint32{":1.root": 0})
	if err := m.SetUserLinger(":1.root", 1000, false, false); err != nil {
		t.Fatal(err)
	}
	if got := listUIDs(t, m); len(got) != 0 {
		t.Errorf("after disable-linger ListUsers %v, want none", got)
	}
	if _, err := m.GetUser(1000); err == nil {
		t.Error("GetUser found the user after disable-linger")
	}
	if s := compatUserState(t, 1000); s != "(no file)" {
		t.Errorf("after disable-linger STATE=%s, want no record", s)
	}
	waitUntil(t, 5*time.Second, "UserRemoved", func() bool {
		return slices.Equal(sig.get(), []string{"UserNew", "UserRemoved"})
	})
}

// enable-linger for a user who is not logged in adds the user, as
// systemd's method_set_user_linger does (user_start).
func TestEnableLingerAddsTheUser(t *testing.T) {
	m, h, sig := lingerUserWorld(t, 0)
	fakeBus(t, map[dbus.Sender]uint32{":1.root": 0})
	if err := m.SetUserLinger(":1.root", 1000, true, false); err != nil {
		t.Fatal(err)
	}
	if got := listUIDs(t, m); !slices.Equal(got, []uint32{1000}) {
		t.Fatalf("ListUsers %v after enable-linger", got)
	}
	if s := userProp(t, h, 1000, "State"); s != "lingering" {
		t.Errorf("User.State=%v, want lingering", s)
	}
	waitUntil(t, 5*time.Second, "UserNew", func() bool { return slices.Equal(sig.get(), []string{"UserNew"}) })
}

// After the last logout a user who does not linger is kept, "closing",
// for UserStopDelaySec, while their service manager still runs, as
// systemd's user_may_gc keeps them; then removed, with UserRemoved. A
// login within the delay keeps the user.
func TestUserClosingDuringStopDelay(t *testing.T) {
	m, h, sig := lingerUserWorld(t, time.Hour)
	// A failure below must not leave the hour's timer for the cleanup
	// to wait out.
	t.Cleanup(func() {
		um := &m.userMgrs
		um.mu.Lock()
		defer um.mu.Unlock()
		for uid, tm := range um.stops {
			if tm.Stop() {
				um.inflight.Done()
			}
			delete(um.stops, uid)
		}
	})
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, UserName: "alice", Class: "user"})
	if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000, Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	m.registerUserObject(UserRecord{UID: 1000, Name: "alice"})
	if err := m.releaseSession("c1"); err != nil {
		t.Fatal(err)
	}
	if got := listUIDs(t, m); !slices.Equal(got, []uint32{1000}) {
		t.Fatalf("within UserStopDelaySec ListUsers %v, want the user, closing", got)
	}
	if s := userProp(t, h, 1000, "State"); s != "closing" {
		t.Errorf("within UserStopDelaySec User.State=%v, want closing", s)
	}
	if s := compatUserState(t, 1000); s != "closing" {
		t.Errorf("within UserStopDelaySec STATE=%s, want closing", s)
	}

	// A login within the delay: online again, and the removal is off.
	putSession(t, SessionRecord{ID: "c2", UserID: 1000, UserName: "alice", Class: "user"})
	sessionMu.Lock()
	m.refreshActiveLocked()
	sessionMu.Unlock()
	m.startUserManager(1000, "alice")
	if s := userProp(t, h, 1000, "State"); s != "online" && s != "active" {
		t.Errorf("logged in again: User.State=%v", s)
	}
	if got := sig.get(); slices.Contains(got, "UserRemoved") {
		t.Errorf("signals %v: the user was removed", got)
	}
}

// When UserStopDelaySec runs out the closing user goes, with UserRemoved.
func TestClosingUserGoesAfterStopDelay(t *testing.T) {
	m, _, sig := lingerUserWorld(t, 20*time.Millisecond)
	putSession(t, SessionRecord{ID: "c2", UserID: 1000, UserName: "alice", Class: "user"})
	if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000, Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	m.registerUserObject(UserRecord{UID: 1000, Name: "alice"})
	if err := m.releaseSession("c2"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, "the user to go after UserStopDelaySec", func() bool {
		return !fileExists(userFile(1000)) && !fileExists(compatUserFile(1000))
	})
	waitUntil(t, 5*time.Second, "UserRemoved", func() bool {
		return slices.Equal(sig.get(), []string{"UserNew", "UserRemoved"})
	})
}

// User.State follows systemd's user_get_state: sessions that do not pin
// the user (manager classes) do not count.
func TestUserStateRules(t *testing.T) {
	prevVT := currentVT.Load()
	currentVT.Store(2)
	t.Cleanup(func() { currentVT.Store(prevVT) })
	front := SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0", VTNr: 2}
	back := SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 3}
	mgr := SessionRecord{ID: "c3", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "manager"}
	for _, c := range []struct {
		recs    []SessionRecord
		lingers bool
		want    string
	}{
		{[]SessionRecord{front, back}, false, "active"},
		{[]SessionRecord{back}, true, "online"},
		{[]SessionRecord{mgr}, false, "closing"},
		{[]SessionRecord{mgr}, true, "lingering"},
		{nil, true, "lingering"},
		{nil, false, "closing"},
	} {
		if got := userState(c.recs, 1000, c.lingers); got != c.want {
			t.Errorf("%v lingers=%v: %s, want %s", c.recs, c.lingers, got, c.want)
		}
	}
}
