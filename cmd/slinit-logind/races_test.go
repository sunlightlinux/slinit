package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/godbus/dbus/v5"
)

// What real logins do at the same time, for the race detector and for the
// state that is left. The calls come in on goroutines of their own.

// atOnce runs f(0) to f(n-1) together and waits for all of them.
func atOnce(n int, f func(i int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			f(i)
		}()
	}
	close(start)
	wg.Wait()
}

// sessionsWorld is a manager CreateSession works on, in a user namespace,
// where a user goes with their last session.
func sessionsWorld(t *testing.T) *manager {
	m := nsLogind(t)
	cfg := defaultButtonConfig()
	cfg.UserStopDelay = 0
	m.buttons = cfg
	t.Cleanup(func() { m.userMgrs.inflight.Wait() })
	return m
}

func (m *manager) loginForTest(leader uint32) (string, *dbus.Error) {
	id, _, _, _, _, _, _, _, err := m.CreateSession(root, 0, leader,
		"login", "tty", "user", "", "", 0, "", "", false, "", "", nil)
	return id, err
}

// nothingLeft says what is left of sessions and users that have all gone.
func nothingLeft(t *testing.T) {
	t.Helper()
	for _, pat := range []string{
		filepath.Join(stateRoot, "sessions", "*"), filepath.Join(stateRoot, "users", "*"),
		filepath.Join(compatRoot, "sessions", "*"), filepath.Join(compatRoot, "users", "*"),
	} {
		if left, _ := filepath.Glob(pat); len(left) != 0 {
			t.Errorf("left behind: %q", left)
		}
	}
}

// One leader leads one session, however many ask at once: a PAM stack with
// the module twice, or a caller that gave up waiting and asks again.
func TestOneLeaderManyCreateSessions(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := sessionsWorld(t)
	leader := nsLeader(t)
	ids := make([]string, 16)
	atOnce(len(ids), func(i int) {
		id, err := m.loginForTest(leader)
		if err != nil && err.Name != "org.freedesktop.login1.SessionBusy" {
			t.Errorf("CreateSession: %v, want a session or SessionBusy", err)
		}
		ids[i] = id
	})
	var made []string
	for _, id := range ids {
		if id != "" {
			made = append(made, id)
		}
	}
	if recs := loadSessionRecords(); len(made) != 1 || len(recs) != 1 || recs[0].ID != made[0] {
		t.Fatalf("one leader has sessions %q, records %v", made, recs)
	}
	if err := m.releaseSession(made[0]); err != nil {
		t.Fatal(err)
	}
	nothingLeft(t)
}

// A user logs in again while their last session is being ended: the new
// session has its user, whichever comes first.
func TestLoginWhileTheLastSessionEnds(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := sessionsWorld(t)
	last, err := m.loginForTest(nsLeader(t))
	if err != nil {
		t.Fatal(err)
	}
	for range 25 {
		var next string
		leader := nsLeader(t)
		atOnce(2, func(i int) {
			if i == 0 {
				if err := m.releaseSession(last); err != nil {
					t.Errorf("ending %s: %v", last, err)
				}
				return
			}
			id, err := m.loginForTest(leader)
			if err != nil {
				t.Errorf("CreateSession: %v", err)
			}
			next = id
		})
		if t.Failed() {
			return
		}
		recs := loadSessionRecords()
		if len(recs) != 1 || recs[0].ID != next {
			t.Fatalf("sessions %v, want %s alone", recs, next)
		}
		if !fileExists(userFile(0)) || !fileExists(compatUserFile(0)) || !fileExists(compatSessionFile(next)) {
			t.Fatalf("session %s has no user, or no record for sd-login", next)
		}
		if st, err := os.Stat(recs[0].RuntimePath); err != nil || !st.IsDir() {
			t.Fatalf("session %s has no runtime directory: %v", next, err)
		}
		last = next
	}
	if err := m.releaseSession(last); err != nil {
		t.Fatal(err)
	}
	nothingLeft(t)
}

// ReleaseSession at logout, and the leader's exit right behind it: the
// session ends once, and whoever comes second finds it gone.
func TestReleaseAndLeaderExitTogether(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := sessionsWorld(t)
	for range 25 {
		cmd := exec.Command("sleep", "60")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		id, derr := m.loginForTest(uint32(cmd.Process.Pid))
		if derr != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			t.Fatal(derr)
		}
		atOnce(2, func(i int) {
			if i == 0 {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return
			}
			if err := m.ReleaseSession(root, id); err != nil && err.Name != "org.freedesktop.login1.NoSuchSession" {
				t.Errorf("ReleaseSession: %v", err)
			}
		})
		if fileExists(sessionFile(id)) {
			t.Fatalf("session %s is still there", id)
		}
		m.leaderMu.Lock()
		n := len(m.leaderWatches)
		m.leaderMu.Unlock()
		if n != 0 {
			t.Fatalf("%d leader watches left after %s ended", n, id)
		}
	}
	nothingLeft(t)
}

// Compositors come and go on two VTs while the user switches between them.
// What each was told last, the answer to TakeDevice and then the signals,
// is what holds: the device runs for the session in front and is paused
// for the other. One told wrongly draws on a card it has lost, or stays
// black.
func TestControlTakenAndDroppedAcrossVTSwitches(t *testing.T) {
	restartRoots(t)
	orig := compatRoot
	compatRoot = t.TempDir()
	t.Cleanup(func() { compatRoot = orig })
	fakeSysDev(t, 1, 3, "hidraw", "hidraw0", "null")
	resetDevices()
	t.Cleanup(resetDevices)
	notes := captureNotes(t)
	setVT(t, 3)
	m := &manager{}
	type hold struct {
		controller string
		inactive   bool
	}
	var last [2]hold
	var busy atomic.Int32
	busy.Store(2)
	atOnce(3, func(i int) {
		if i == 2 {
			for n := 0; busy.Load() > 0; n++ {
				m.foregroundVTSeen(3 + uint32(n%2))
			}
			return
		}
		defer busy.Add(-1)
		id, vt := fmt.Sprintf("c%d", i+1), uint32(3+i)
		for n := range 200 {
			h := hold{controller: fmt.Sprintf(":%d.%d", i+1, n)}
			if n > 0 {
				releaseControl(id)
			}
			if err := takeControl(id, h.controller, vt, false); err != nil {
				t.Errorf("TakeControl of %s: %v", id, err)
				return
			}
			fd, inactive, err := takeDevice(id, h.controller, 1, 3)
			if err != nil {
				t.Errorf("TakeDevice for %s: %v", id, err)
				return
			}
			_ = fd // the reply's own, closed after its grace
			h.inactive = inactive
			last[i] = h
		}
	})
	// Each was last told something by a signal, whoever came last above.
	m.foregroundVTSeen(3)
	m.foregroundVTSeen(4)
	m.foregroundVTSeen(3)
	if t.Failed() {
		return
	}
	for i, h := range last {
		id := fmt.Sprintf("c%d", i+1)
		paused := h.inactive
		for _, n := range *notes {
			if n.session == id && n.controller == h.controller {
				paused = n.member == "PauseDevice"
			}
		}
		devicesMu.Lock()
		held := devices[id].paused[devKey{1, 3}]
		devicesMu.Unlock()
		if want := i == 1; paused != want || held != want {
			t.Errorf("%s: told paused=%v, held paused=%v, want %v", id, paused, held, want)
		}
	}
}
