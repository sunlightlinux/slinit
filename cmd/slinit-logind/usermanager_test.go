package main

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// noStateRoot is the stateRoot of a test that has not set one.
const noStateRoot = "/dev/null/slinit-logind"

// No test may reach the host's slinit: every call is recorded instead.
// Nor schedule a stop that fires in the middle of another test: the
// tests of the user manager set their own delay.
func TestMain(m *testing.M) {
	// The tests make directories the code under test then refuses when
	// group or others can write to them, so their mode must not depend
	// on the umask of whoever runs the suite: a Jenkins agent has 002.
	syscall.Umask(0o022)
	runSlinitctl = func(args ...string) error { return nil }
	// Nor read the host's udev database or sysfs for a seat's GPU
	// (seatcaps.go): seats are graphical unless a test says otherwise.
	seatHasMasterDevice = func(string) bool { return true }
	// No bus takes the tests' reply descriptors, so each waits out its
	// grace, and a test that takes locks by the hundred would meet the
	// bound on descriptors waiting to be sent.
	replyFDMax = 0
	shippedUserStopDelay = defaultUserStopDelay
	defaultUserStopDelay = -1
	// Nor touch the host's runtime directories (SetUserLinger makes one).
	rt, err := os.MkdirTemp("", "slinit-logind-run-user")
	if err != nil {
		panic(err)
	}
	userRuntimeRoot = rt
	// Nor its records: a test without a stateRoot of its own has none,
	// and what it writes goes nowhere, for root too.
	stateRoot = noStateRoot
	// Nor look among its cgroups for session ids in use: one may well be
	// a c1, the session the tests run in.
	shippedSessionCgroupRoot = sessionCgroupRoot
	sessionCgroupRoot = filepath.Join(rt, "cgroup")
	// Nor write the host's sleep modes: HibernateMode= has a default
	// (platform shutdown), written before every hibernation. Stand-ins
	// listing what a typical kernel offers.
	memSleepPath = filepath.Join(rt, "mem_sleep")
	powerDiskPath = filepath.Join(rt, "disk")
	// Every sleep is there, whatever the host can do; a test of what is
	// not sets probeSleep or this path itself.
	powerStatePath = filepath.Join(rt, "state")
	procSwapsPath, powerResumePath = filepath.Join(rt, "swaps"), filepath.Join(rt, "resume")
	if os.WriteFile(procSwapsPath, []byte(swapsHeader+"/dev/sda2 partition 8388604 0 -2\n"), 0o644) != nil ||
		os.WriteFile(powerResumePath, []byte("8:2\n"), 0o644) != nil {
		panic("cannot write the swap stand-ins")
	}
	if os.WriteFile(powerStatePath, []byte("freeze standby mem disk\n"), 0o644) != nil ||
		os.WriteFile(memSleepPath, []byte("s2idle [deep]\n"), 0o644) != nil ||
		os.WriteFile(powerDiskPath, []byte("[platform] shutdown reboot suspend test_resume\n"), 0o644) != nil {
		panic("cannot write the sleep-mode stand-ins")
	}
	code := m.Run()
	os.RemoveAll(rt)
	os.Exit(code)
}

const swapsHeader = "Filename Type Size Used Priority\n"

// shippedUserStopDelay is the default as built, before TestMain.
var shippedUserStopDelay time.Duration

// shippedSessionCgroupRoot is where sessions go, before TestMain.
var shippedSessionCgroupRoot string

func TestUserStopDelayDefault(t *testing.T) {
	if shippedUserStopDelay != 10*time.Second {
		t.Errorf("UserStopDelaySec default %v, want systemd's 10s", shippedUserStopDelay)
	}
	m := userMgrWorld(t, 1500*time.Millisecond)
	if got := managerPropGet(t, m, "UserStopDelayUSec"); got != uint64(1500000) {
		t.Errorf("UserStopDelayUSec = %v", got)
	}
	m.buttons.UserStopDelay = -1
	if got := managerPropGet(t, m, "UserStopDelayUSec"); got != infinity {
		t.Errorf("UserStopDelayUSec = %v for infinity", got)
	}
}

// A session of a class that wants one starts the user's manager, one of
// a class that does not starts nothing, and the end of the last session
// schedules the stop. In a user namespace, as CreateSession needs root.
func TestCreateSessionStartsTheUserManager(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	cfg := defaultButtonConfig()
	cfg.UserStopDelay = 50 * time.Millisecond
	m.buttons = cfg
	t.Cleanup(func() { m.userMgrs.inflight.Wait() })
	c := recordCtl(t)
	id, _, _, _, _, _, _, _, derr := m.CreateSession(root, 0, nsLeader(t),
		"login", "tty", "user", "", "", 0, "", "", false, "", "", nil)
	if derr != nil {
		t.Fatalf("CreateSession: %v", derr)
	}
	if got := c.wait(1); !slices.Equal(got, []string{"start user-manager@0"}) {
		t.Fatalf("after a user session: %q", got)
	}
	if derr := m.releaseSession(id); derr != nil {
		t.Fatal(derr)
	}
	if got := c.wait(2); !slices.Equal(got, []string{"start user-manager@0", "stop user-manager@0"}) {
		t.Errorf("after its end: %q", got)
	}
	mid, _, _, _, _, _, _, _, derr := m.CreateSession(root, 0, nsLeader(t),
		"login", "tty", "manager", "", "", 0, "", "", false, "", "", nil)
	if derr != nil {
		t.Fatalf("CreateSession(manager): %v", derr)
	}
	time.Sleep(200 * time.Millisecond)
	if got := c.get(); len(got) != 2 {
		t.Errorf("a manager-class session called %q", got[2:])
	}
	// Ended here, not by its leader's death in the cleanups: that would
	// end it on the daemon's goroutine while the cleanups put back the
	// globals it reads. (The leader is a child: CreateSession refuses
	// the daemon's own pid, as systemd-logind does.)
	if derr := m.releaseSession(mid); derr != nil {
		t.Fatal(derr)
	}
	m.userMgrs.inflight.Wait()
}

// ctlCalls records what slinit-logind asks slinitctl for.
type ctlCalls struct {
	mu    sync.Mutex
	calls []string
}

func recordCtl(t *testing.T) *ctlCalls {
	t.Helper()
	c := &ctlCalls{}
	orig := runSlinitctl
	runSlinitctl = func(args ...string) error {
		c.mu.Lock()
		c.calls = append(c.calls, strings.Join(args, " "))
		c.mu.Unlock()
		return nil
	}
	t.Cleanup(func() { runSlinitctl = orig })
	return c
}

func (c *ctlCalls) get() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls)
}

// wait returns the calls once there are n, or what there is after 2s.
func (c *ctlCalls) wait(n int) []string {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if got := c.get(); len(got) >= n {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
	return c.get()
}

// userMgrWorld is a manager with UserStopDelaySec = delay and session
// state in a temporary directory.
func userMgrWorld(t *testing.T, delay time.Duration) *manager {
	t.Helper()
	orig := stateRoot
	stateRoot = t.TempDir()
	t.Cleanup(func() { stateRoot = orig })
	origLinger := lingerDirs
	lingerDirs = []string{t.TempDir()}
	t.Cleanup(func() { lingerDirs = origLinger })
	cfg := defaultButtonConfig()
	cfg.UserStopDelay = delay
	m := &manager{inhibitors: newInhibitRegistry(), buttons: cfg}
	// Before the globals go back (cleanups run last first): nothing of
	// this manager may still be reading them.
	t.Cleanup(func() {
		m.userMgrs.close()
		m.userMgrs.retries.Wait()
		m.userMgrs.inflight.Wait()
	})
	return m
}

func TestWantsUserManager(t *testing.T) {
	for _, tc := range []struct {
		class, typ string
		uid        uint32
		want       bool
	}{
		{"user", "tty", 1000, true}, {"", "tty", 1000, true}, {"user-early", "tty", 1000, true},
		{"greeter", "x11", 1000, true}, {"lock-screen", "wayland", 1000, true}, {"background", "unspecified", 1000, true},
		{"background-light", "", 1000, false}, {"manager", "", 1000, false}, {"manager-early", "", 1000, false},
		{"none", "", 1000, false}, {"user-incomplete", "tty", 1000, false}, {"user-light", "tty", 1000, false},
		// systemd's default class for system users and root: no manager
		// for cron (background) or a tty/ssh login of a system account;
		// root's tty login is user-early, with one; a graphical login and
		// a greeter have one.
		{"background", "unspecified", 0, false}, {"background", "unspecified", 105, false},
		{"user", "tty", 105, false}, {"user", "", 105, false}, {"user", "wayland", 105, true},
		{"greeter", "x11", 105, true}, {"user", "tty", 0, true}, {"user-early", "tty", 105, true},
	} {
		if got := wantsUserManager(tc.class, tc.typ, tc.uid); got != tc.want {
			t.Errorf("%q %q uid %d: %v, want %v", tc.class, tc.typ, tc.uid, got, tc.want)
		}
	}
}

// The user's last session gone, their manager stops UserStopDelaySec
// later; a session in between calls the stop off.
func TestUserManagerStopsAfterTheDelay(t *testing.T) {
	m := userMgrWorld(t, 150*time.Millisecond)
	c := recordCtl(t)
	putSession(t, SessionRecord{ID: "c1", UserID: 1000})
	m.startUserManager(1000, "nobody-here")
	if got := c.wait(1); !slices.Equal(got, []string{"start user-manager@1000"}) {
		t.Fatalf("calls %q", got)
	}
	_ = os.Remove(sessionFile("c1"))
	sessionMu.Lock()
	m.userManagerLastSessionGone(1000, "nobody-here")
	sessionMu.Unlock()
	time.Sleep(50 * time.Millisecond)
	if got := c.get(); len(got) != 1 {
		t.Fatalf("stopped before the delay: %q", got)
	}
	if got := c.wait(2); !slices.Equal(got, []string{"start user-manager@1000", "stop user-manager@1000"}) {
		t.Errorf("calls %q", got)
	}

	// A new login within the delay calls the stop off.
	sessionMu.Lock()
	m.userManagerLastSessionGone(1000, "nobody-here")
	sessionMu.Unlock()
	putSession(t, SessionRecord{ID: "c2", UserID: 1000})
	m.startUserManager(1000, "nobody-here")
	time.Sleep(300 * time.Millisecond)
	if got := c.get(); !slices.Equal(got, []string{"start user-manager@1000", "stop user-manager@1000", "start user-manager@1000"}) {
		t.Errorf("after a login within the delay: %q", got)
	}
}

// A session that turned up by the time the delay ran out keeps it, even
// one that did not come through startUserManager.
func TestUserManagerKeptForASessionAtTheDeadline(t *testing.T) {
	m := userMgrWorld(t, 100*time.Millisecond)
	c := recordCtl(t)
	sessionMu.Lock()
	m.userManagerLastSessionGone(1000, "nobody-here")
	sessionMu.Unlock()
	if err := writeJSONAtomic(sessionFile("c9"), SessionRecord{ID: "c9", UserID: 1000}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := c.get(); len(got) != 0 {
		t.Errorf("calls %q, want none", got)
	}
}

// infinity keeps every manager, and linger keeps the user's.
func TestUserManagerKeptForInfinityAndLinger(t *testing.T) {
	m := userMgrWorld(t, -1)
	c := recordCtl(t)
	sessionMu.Lock()
	m.userManagerLastSessionGone(1000, "nobody-here")
	sessionMu.Unlock()

	m2 := userMgrWorld(t, 50*time.Millisecond)
	if err := os.WriteFile(filepath.Join(lingerDirs[0], "lingerer"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	sessionMu.Lock()
	m2.userManagerLastSessionGone(1001, "lingerer")
	sessionMu.Unlock()
	time.Sleep(250 * time.Millisecond)
	if got := c.get(); len(got) != 0 {
		t.Errorf("calls %q, want none", got)
	}
}

// The last session's end goes through userManagerLastSessionGone; an
// earlier one's does not.
func TestReleaseSessionSchedulesTheStop(t *testing.T) {
	m := userMgrWorld(t, 50*time.Millisecond)
	c := recordCtl(t)
	for _, id := range []string{"c1", "c2"} {
		if err := writeJSONAtomic(sessionFile(id), SessionRecord{ID: id, UserID: 1000, UserName: "nobody-here"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.releaseSession("c1"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := c.get(); len(got) != 0 {
		t.Fatalf("calls %q with c2 still open", got)
	}
	if err := m.releaseSession("c2"); err != nil {
		t.Fatal(err)
	}
	if got := c.wait(1); !slices.Equal(got, []string{"stop user-manager@1000"}) {
		t.Errorf("calls %q", got)
	}
}

// At startup the managers of lingering users come up, with a runtime
// directory; a name that is no user is skipped.
func TestLingeringUserManagersStart(t *testing.T) {
	m := userMgrWorld(t, time.Second)
	c := recordCtl(t)
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	origRT := userRuntimeRoot
	userRuntimeRoot = t.TempDir()
	t.Cleanup(func() { userRuntimeRoot = origRT })
	for _, n := range []string{me.Username, "no-such-user-xyz"} {
		if err := os.WriteFile(filepath.Join(lingerDirs[0], n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m.startLingeringUserManagers()
	if got := c.wait(1); !slices.Equal(got, []string{"start user-manager@" + me.Uid}) {
		t.Errorf("calls %q", got)
	}
	if fi, err := os.Stat(filepath.Join(userRuntimeRoot, me.Uid)); err != nil || !fi.IsDir() {
		t.Errorf("runtime directory: %v", err)
	}
}

func TestUserStopDelayConfig(t *testing.T) {
	for _, tc := range []struct {
		line string
		want time.Duration
	}{
		{"", defaultUserStopDelay},
		{"UserStopDelaySec=30\n", 30 * time.Second},
		{"UserStopDelaySec=2min\n", 2 * time.Minute},
		{"UserStopDelaySec=infinity\n", -1},
		{"UserStopDelaySec=0\n", 0},
	} {
		c := parseButtonConfigForTest(t, "[Login]\n"+tc.line)
		if c.UserStopDelay != tc.want {
			t.Errorf("%q: %v, want %v", tc.line, c.UserStopDelay, tc.want)
		}
	}
}

func parseButtonConfigForTest(t *testing.T, text string) buttonConfig {
	t.Helper()
	c := defaultButtonConfig()
	c.parse(text, "test")
	return c
}

// managerPropGet reads one Manager property through its spec, as the
// exported Properties interface does.
func managerPropGet(t *testing.T, m *manager, name string) any {
	t.Helper()
	for _, p := range managerPropSpec {
		if p.Name == name {
			return p.Get(m)
		}
	}
	t.Fatalf("no Manager property %s", name)
	return nil
}

// enable-linger starts the user's manager, as systemd's user_start does;
// disable-linger with no session left schedules its stop.
func TestSetUserLingerStartsAndStopsTheManager(t *testing.T) {
	m := userMgrWorld(t, 50*time.Millisecond)
	passwd := filepath.Join(t.TempDir(), "passwd")
	if err := os.WriteFile(passwd, []byte("alice:x:1000:1000::/home/alice:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prevPW := passwdPath
	passwdPath = passwd
	t.Cleanup(func() { passwdPath = prevPW })
	fakeBus(t, map[dbus.Sender]uint32{":1.root": 0})
	c := recordCtl(t)
	if err := m.SetUserLinger(":1.root", dbus.Message{}, 1000, true, false); err != nil {
		t.Fatal(err)
	}
	if got := c.wait(1); !slices.Equal(got, []string{"start user-manager@1000"}) {
		t.Fatalf("after enable-linger: %q", got)
	}
	if err := m.SetUserLinger(":1.root", dbus.Message{}, 1000, false, false); err != nil {
		t.Fatal(err)
	}
	if got := c.wait(2); !slices.Equal(got, []string{"start user-manager@1000", "stop user-manager@1000"}) {
		t.Errorf("after disable-linger: %q", got)
	}
}

// A start that runs once the user has neither a session nor linger is
// dropped, and so is a stop once they have one: a user's calls are made
// one at a time and decide when they run, so a 0s UserStopDelaySec after
// a short session cannot leave the manager running with nobody there.
func TestUserManagerCallsDecideWhenTheyRun(t *testing.T) {
	m := userMgrWorld(t, 0)
	c := recordCtl(t)
	m.startUserManager(1000, "nobody-here") // the session already ended
	m.userMgrs.inflight.Wait()
	if got := c.get(); len(got) != 0 {
		t.Fatalf("calls %q for a user with no session", got)
	}
	putSession(t, SessionRecord{ID: "c1", UserID: 1000})
	sessionMu.Lock()
	m.userManagerLastSessionGone(1000, "nobody-here")
	sessionMu.Unlock()
	m.userMgrs.inflight.Wait()
	if got := c.get(); len(got) != 0 {
		t.Errorf("calls %q while a session is open", got)
	}
}

// Promoted from user-incomplete to user, a session gets the user's
// manager, as systemd's session_set_class starts it.
func TestSetClassStartsTheUserManager(t *testing.T) {
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, UserName: "alice", Class: "user-incomplete", Type: "wayland"})
	c := recordCtl(t)
	so := &sessionObject{m: m, id: "c1"}
	if err := so.SetClass(":1.alice", "user"); err != nil {
		t.Fatal(err)
	}
	if got := c.wait(1); !slices.Equal(got, []string{"start user-manager@1000"}) {
		t.Errorf("calls %q", got)
	}
}

// TerminateUser, on the manager and on the user object, ends the user's
// service manager as well, at once: the sessions alone went, and a
// lingering user's services ran on, as did everyone's with
// UserStopDelaySec=infinity.
func TestTerminateUserStopsTheManager(t *testing.T) {
	fakeBus(t, map[dbus.Sender]uint32{root: 0})
	for _, tc := range []struct {
		name  string
		delay time.Duration
		calls func(m *manager) *dbus.Error
	}{
		{"lingering", time.Hour, func(m *manager) *dbus.Error { return m.TerminateUser(root, dbus.Message{}, 1000) }},
		{"infinity", -1, func(m *manager) *dbus.Error { return (&userObject{m: m, uid: 1000}).Terminate(root, dbus.Message{}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, _, _ := lingerUserWorld(t, tc.delay)
			c := recordCtl(t)
			if tc.name == "lingering" {
				linger(t, "alice")
			}
			sessionMu.Lock()
			m.ensureLingerUserLocked(1000, "alice", "/run/user/1000")
			sessionMu.Unlock()
			putSession(t, SessionRecord{ID: "c1", UserID: 1000, UserName: "alice"})
			if err := tc.calls(m); err != nil {
				t.Fatal(err)
			}
			if got := c.wait(1); !slices.Equal(got, []string{"stop user-manager@1000"}) {
				t.Errorf("calls %q, want the stop", got)
			}
			m.userMgrs.inflight.Wait()
			if got := listUIDs(t, m); len(got) != 0 {
				t.Errorf("users still listed: %v", got)
			}
			if tc.name == "lingering" && !userLingers("alice") {
				t.Error("linger was switched off")
			}
		})
	}
}

// A session opened while the termination was under way keeps the manager.
func TestTerminateUserSparesANewLogin(t *testing.T) {
	m := userMgrWorld(t, time.Hour)
	c := recordCtl(t)
	l := m.userMgrs.userLock(1000)
	l.Lock()
	m.terminateUser(1000)
	putSession(t, SessionRecord{ID: "c2", UserID: 1000})
	l.Unlock()
	m.userMgrs.inflight.Wait()
	if got := c.get(); len(got) != 0 {
		t.Errorf("calls %q, want none", got)
	}
}

// Without a user-manager template the stop after a user's last session is no
// error, also when no start was tried before: a light session starts none, and
// a restarted slinit-logind does not remember one. Any other failure is said.
func TestStopWithoutATemplateIsNoError(t *testing.T) {
	for _, tc := range []struct {
		err  string
		says bool
	}{
		{"exit status 1: slinitctl: Error: service 'user-manager@1000' not found", false},
		{"exit status 1: slinitctl: Error: service 'user-manager@1000' could not be loaded: 'x', which it depends on, was not found", true},
		{"exit status 1: slinitctl: Error: cannot connect", true},
	} {
		m, _, _ := lingerUserWorld(t, 0)
		orig, origErr := runSlinitctl, os.Stderr
		f, err := os.Create(filepath.Join(t.TempDir(), "log"))
		if err != nil {
			t.Fatal(err)
		}
		runSlinitctl = func(...string) error { return errors.New(tc.err) }
		os.Stderr = f
		m.stopUserManager(1000, "alice", false)
		runSlinitctl, os.Stderr = orig, origErr
		f.Close()
		b, _ := os.ReadFile(f.Name())
		if said := strings.Contains(string(b), "stopping user-manager@1000"); said != tc.says {
			t.Errorf("slinitctl: %s\nlogged: %q", tc.err, b)
		}
	}
}

// The user's object names their service manager, as systemd-logind's
// names user@UID.service.
func TestUserObjectService(t *testing.T) {
	origState := stateRoot
	stateRoot = t.TempDir()
	t.Cleanup(func() { stateRoot = origState })
	m := &manager{}
	p := m.userPropsSpec(UserRecord{UID: 1000, Name: "nobody-by-this-name"})[userIface]["Service"]
	if p == nil || p.Value != "user-manager@1000" {
		t.Errorf("Service is %+v, want user-manager@1000", p)
	}
}
