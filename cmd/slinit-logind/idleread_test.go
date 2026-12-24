package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
	"golang.org/x/sys/unix"
)

// ttyWorld gives a test a /dev of its own holding tty3, last used at the
// clock's current time, and returns the clock and tty3's path.
func ttyWorld(t *testing.T) (*time.Time, string) {
	t.Helper()
	now := idleWorld(t)
	dev := t.TempDir()
	orig := ttyDevDir
	ttyDevDir = dev
	t.Cleanup(func() { ttyDevDir = orig })
	tty := filepath.Join(dev, "tty3")
	if err := os.WriteFile(tty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	touchTTY(t, tty, *now)
	return now, tty
}

func touchTTY(t *testing.T, tty string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(tty, at, at); err != nil {
		t.Fatal(err)
	}
}

// objProp reads one property through the object's exported Properties
// interface, as a client does.
func objProp(t *testing.T, h objectLookup, path dbus.ObjectPath, iface, name string) any {
	t.Helper()
	obj, ok := h.LookupObject(path)
	if !ok {
		t.Fatalf("no object %s", path)
	}
	in, ok := obj.LookupInterface("org.freedesktop.DBus.Properties")
	if !ok {
		t.Fatalf("%s has no Properties interface", path)
	}
	meth, ok := in.LookupMethod("Get")
	if !ok {
		t.Fatal("no Get")
	}
	out, err := meth.Call(&iface, &name)
	if err != nil {
		t.Fatalf("Get(%s): %v", name, err)
	}
	return out[0].(dbus.Variant).Value()
}

// A text session's IdleHint was the value the IdleAction loop last
// stored, so with no IdleAction or StopIdleSessionSec configured it read
// false for good. systemd computes it from the terminal's atime on every
// read (session_get_idle_hint), and so do the user's aggregate and the
// session's own GetAll.
func TestTTYIdleHintReadOnGet(t *testing.T) {
	now, tty := ttyWorld(t)
	m, h := exportBus(t)
	used := *now
	c1 := SessionRecord{ID: "c1", UserID: 1000, Type: "tty", TTY: tty}
	putSession(t, c1)
	if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000}); err != nil {
		t.Fatal(err)
	}
	m.registerSessionObject(c1)
	m.registerUserObject(UserRecord{UID: 1000})

	*now = used.Add(29 * time.Minute)
	if objProp(t, h, sessionPath("c1"), sessionIface, "IdleHint") != false {
		t.Error("idle 29 minutes after the last keystroke, IdleActionSec being 30")
	}
	*now = used.Add(31 * time.Minute)
	if objProp(t, h, sessionPath("c1"), sessionIface, "IdleHint") != true {
		t.Error("Session.IdleHint false 31 minutes after the last keystroke")
	}
	if got, want := objProp(t, h, sessionPath("c1"), sessionIface, "IdleSinceHint"), uint64(used.UnixMicro()); got != want {
		t.Errorf("Session.IdleSinceHint=%v, want the atime %v", got, want)
	}
	if objProp(t, h, userPath(1000), userIface, "IdleHint") != true {
		t.Error("User.IdleHint false with its only session idle")
	}

	// A keystroke: not idle any more, on the next read.
	touchTTY(t, tty, *now)
	if objProp(t, h, sessionPath("c1"), sessionIface, "IdleHint") != false {
		t.Error("Session.IdleHint still true after a keystroke")
	}
	if objProp(t, h, userPath(1000), userIface, "IdleHint") != false {
		t.Error("User.IdleHint still true after a keystroke")
	}
}

// How long a terminal must be unused is systemd's: the shorter of
// IdleActionSec and StopIdleSessionSec, and with neither, never.
func TestTTYIdleDelayFollowsConfig(t *testing.T) {
	now, _ := ttyWorld(t)
	used := *now
	rec := SessionRecord{ID: "c1", UserID: 1000, Type: "tty", TTY: "tty3"}
	m := &manager{inhibitors: newInhibitRegistry()}
	set := func(conf string) {
		c := defaultButtonConfig()
		c.parse(conf, "t")
		m.buttons = c
	}

	set("[Login]\nIdleActionSec=10min\nStopIdleSessionSec=5min\n")
	if idle, _ := m.sessionIdle(rec, used.Add(4*time.Minute)); idle {
		t.Error("idle after 4 minutes with StopIdleSessionSec=5min")
	}
	if idle, since := m.sessionIdle(rec, used.Add(5*time.Minute)); !idle || !since.Equal(used) {
		t.Errorf("after 5 minutes: idle=%v since=%v, want true since %v", idle, since, used)
	}

	set("[Login]\nIdleActionSec=0\n")
	idle, since := m.sessionIdle(rec, used.Add(24*time.Hour))
	if idle || !since.Equal(used) {
		t.Errorf("IdleActionSec=0, no StopIdleSessionSec: idle=%v since=%v, want false since the atime", idle, since)
	}
}

// Only a tty session is read from a terminal, and only a class someone
// sits in front of is idle at all. A session with no type is a tty
// session when it has a terminal and no display, as systemd types it at
// creation.
func TestTTYIdleOnlyForTTYSessions(t *testing.T) {
	now, _ := ttyWorld(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	later := now.Add(time.Hour)
	for _, c := range []struct {
		rec  SessionRecord
		want bool
	}{
		{SessionRecord{ID: "c1", Type: "tty", TTY: "tty3"}, true},
		{SessionRecord{ID: "c2", TTY: "tty3"}, true},
		{SessionRecord{ID: "c3", TTY: "tty3", Display: ":0"}, false},
		{SessionRecord{ID: "c4", Type: "unspecified", TTY: "tty3"}, false},
		{SessionRecord{ID: "c5", Type: "web", TTY: "tty3"}, false},
		{SessionRecord{ID: "c6", Type: "tty", TTY: "tty3", Class: "background"}, false},
	} {
		if idle, _ := m.sessionIdle(c.rec, later); idle != c.want {
			t.Errorf("%+v: idle=%v, want %v", c.rec, idle, c.want)
		}
	}
}

// The terminal is read only under /dev, and a link there is read as the
// link: a session's TTY may not stand for the atime of another file.
func TestTTYAtimeStaysInDev(t *testing.T) {
	_, tty := ttyWorld(t)
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{outside, "../" + filepath.Base(filepath.Dir(outside)) + "/secret", "/etc/passwd"} {
		if _, ok := ttyAtime(name); ok {
			t.Errorf("ttyAtime(%q) read a file outside /dev", name)
		}
	}
	if _, ok := ttyAtime(tty); !ok {
		t.Error("an absolute path under /dev was not read")
	}
	link := filepath.Join(ttyDevDir, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
	touchTTY(t, outside, old)
	if at, ok := ttyAtime("link"); ok && at.Equal(old) {
		t.Error("ttyAtime followed a link out of /dev")
	}
}

// A tty session opened without a terminal (an ssh login) is read from
// its leader's controlling terminal, as systemd's
// get_process_ctty_atime: tty_nr in /proc/PID/stat, then
// /dev/char/MAJOR:MINOR or, for a pseudo-terminal, /dev/pts/MINOR, which
// must be that very device.
func TestTTYIdleFromLeaderCtty(t *testing.T) {
	now, _ := ttyWorld(t)
	used := *now
	proc := t.TempDir()
	origProc, origL, origS := procDir, ttyLstat, ttyStat
	procDir = proc
	t.Cleanup(func() { procDir, ttyLstat, ttyStat = origProc, origL, origS })
	const pid = 4242
	// pts/5 is 136:5; tty_nr is the kernel's encoding of it. comm holds a
	// ") " to check the fields are counted after the last one.
	if err := os.MkdirAll(filepath.Join(proc, strconv.Itoa(pid)), 0o755); err != nil {
		t.Fatal(err)
	}
	stat := strconv.Itoa(pid) + " (a) b) S 1 4242 4242 " + strconv.Itoa(136<<8|5) + " 4242 0 0 0\n"
	if err := os.WriteFile(filepath.Join(proc, strconv.Itoa(pid), "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	rdev := unix.Mkdev(136, 5)
	var asked []string
	fake := func(path string, st *unix.Stat_t) error {
		asked = append(asked, path)
		if path != filepath.Join(ttyDevDir, "pts", "5") {
			return unix.ENOENT
		}
		*st = unix.Stat_t{Mode: unix.S_IFCHR | 0o620, Rdev: rdev, Atim: unix.NsecToTimespec(used.UnixNano())}
		return nil
	}
	ttyLstat, ttyStat = fake, fake

	m := &manager{inhibitors: newInhibitRegistry()}
	rec := SessionRecord{ID: "c1", UserID: 1000, Type: "tty", LeaderPID: pid}
	idle, since := m.sessionIdle(rec, used.Add(31*time.Minute))
	if !idle || !since.Equal(used) {
		t.Errorf("idle=%v since=%v, want true since %v (looked at %v)", idle, since, used, asked)
	}

	// Another device at that path is not the leader's terminal.
	rdev = unix.Mkdev(136, 6)
	if idle, _ := m.sessionIdle(rec, used.Add(31*time.Minute)); idle {
		t.Error("read a /dev/pts node that is not the leader's terminal")
	}
	// No controlling terminal: tty_nr 0.
	rdev = unix.Mkdev(136, 5)
	if err := os.WriteFile(filepath.Join(proc, strconv.Itoa(pid), "stat"), []byte(strconv.Itoa(pid)+" (a) S 1 1 1 0 1 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if idle, _ := m.sessionIdle(rec, used.Add(31*time.Minute)); idle {
		t.Error("idle with no controlling terminal")
	}
}

// The aggregates combine as systemd's: idle since the latest of the idle
// sessions, or not idle since the earliest of the busy ones; the machine
// with no session counts from when the daemon started, under a block
// lock on idle too.
func TestIdleAggregateTimestamps(t *testing.T) {
	now := idleWorld(t)
	start := now.Add(-time.Hour)
	m := &manager{inhibitors: newInhibitRegistry(), idleBase: start}
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland"})
	putSession(t, SessionRecord{ID: "c2", UserID: 1000, Type: "wayland"})
	first := *now
	m.setIdleHint("c1", false)
	*now = now.Add(time.Minute)
	m.setIdleHint("c2", false)
	if idle, since := m.aggregateIdle(loadSessionRecords(), *now); idle || !since.Equal(first) {
		t.Errorf("both busy: idle=%v since=%v, want false since the earlier %v", idle, since, first)
	}
	if idle, since := m.managerIdle(*now); idle || !since.Equal(first) {
		t.Errorf("manager, both busy: idle=%v since=%v, want false since the earlier %v", idle, since, first)
	}
	if err := os.Remove(sessionFile("c1")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sessionFile("c2")); err != nil {
		t.Fatal(err)
	}
	if idle, since := m.managerIdle(*now); !idle || !since.Equal(start) {
		t.Errorf("no sessions: idle=%v since=%v, want true since start-up %v", idle, since, start)
	}
	lock := addDirect(t, m.inhibitors, "idle", "block")
	defer lock.Close()
	if idle, since := m.managerIdle(*now); idle || !since.Equal(start) {
		t.Errorf("block lock: idle=%v since=%v, want false since start-up %v", idle, since, start)
	}
}

// leaderCttyWorld is TestTTYIdleFromLeaderCtty's /proc: leader 4242 on
// pts/5, last used at the clock's time, which it returns.
func leaderCttyWorld(t *testing.T) (time.Time, uint32) {
	t.Helper()
	now, _ := ttyWorld(t)
	used := *now
	proc := t.TempDir()
	origProc, origL, origS := procDir, ttyLstat, ttyStat
	procDir = proc
	t.Cleanup(func() { procDir, ttyLstat, ttyStat = origProc, origL, origS })
	const pid = 4242
	if err := os.MkdirAll(filepath.Join(proc, strconv.Itoa(pid)), 0o755); err != nil {
		t.Fatal(err)
	}
	stat := strconv.Itoa(pid) + " (a) S 1 4242 4242 " + strconv.Itoa(136<<8|5) + " 4242 0 0 0\n"
	if err := os.WriteFile(filepath.Join(proc, strconv.Itoa(pid), "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := func(path string, st *unix.Stat_t) error {
		if path != filepath.Join(ttyDevDir, "pts", "5") {
			return unix.ENOENT
		}
		*st = unix.Stat_t{Mode: unix.S_IFCHR | 0o620, Rdev: unix.Mkdev(136, 5), Atim: unix.NsecToTimespec(used.UnixNano())}
		return nil
	}
	ttyLstat, ttyStat = fake, fake
	return used, pid
}

// A session whose TTY cannot be read falls back to its leader's
// controlling terminal too, as systemd's session_get_idle_hint does for
// any tty session (not only one with no TTY).
func TestTTYIdleFallsBackWhenTTYUnreadable(t *testing.T) {
	used, pid := leaderCttyWorld(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	rec := SessionRecord{ID: "c1", UserID: 1000, Type: "tty", TTY: "pts/9", LeaderPID: pid}
	if idle, since := m.sessionIdle(rec, used.Add(31*time.Minute)); !idle || !since.Equal(used) {
		t.Errorf("TTY gone: idle=%v since=%v, want true since %v from the leader's terminal", idle, since, used)
	}
}

// A leader recorded by its pidfd that is gone is not asked: its number
// may be another process's, whose terminal says nothing of the session.
func TestTTYIdleLeaderGoneNotRead(t *testing.T) {
	used, pid := leaderCttyWorld(t)
	m := &manager{inhibitors: newInhibitRegistry()}
	// 4242 in the fake /proc, but the process recorded at creation (this
	// pidfd inode) is not the one holding the number now.
	rec := SessionRecord{ID: "c1", UserID: 1000, Type: "tty", LeaderPID: pid, LeaderPIDFDID: 1<<62 + 7}
	if rec.leaderPIDFDID() != 0 {
		t.Skip("pid 4242 is this pidfd inode on this host")
	}
	if idle, _ := m.sessionIdle(rec, used.Add(31*time.Minute)); idle {
		t.Error("read the terminal of a process that is not the recorded leader")
	}
}

// The daemon reads each terminal once when it goes over all the sessions,
// though each counts for its user, its seat and the machine too.
func TestPublishIdleReadsATerminalOnce(t *testing.T) {
	now := idleWorld(t)
	orig := ttyLstat
	t.Cleanup(func() { ttyLstat = orig })
	reads := 0
	ttyLstat = func(path string, st *unix.Stat_t) error {
		reads++
		st.Atim = unix.NsecToTimespec(now.UnixNano())
		return nil
	}
	m := emitTestManager(t, &sink{})
	m.inhibitors, m.idleBase = newInhibitRegistry(), now.Add(-time.Hour)
	idle := map[string]*prop.Prop{
		"IdleHint": {Value: true}, "IdleSinceHint": {Value: uint64(0)}, "IdleSinceHintMonotonic": {Value: uint64(0)},
	}
	user, err := m.exportProps("/u", prop.Map{userIface: idle}, nil)
	if err != nil {
		t.Fatal(err)
	}
	seat, err := m.exportProps("/s", prop.Map{seatIface: idle}, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.userProps, m.seatProps = map[uint32]*busProps{1000: user}, map[string]*busProps{"seat0": seat}
	for _, id := range []string{"c1", "c2"} {
		putSession(t, SessionRecord{ID: id, UserID: 1000, SeatID: "seat0", Type: "tty", Class: "user", TTY: "pts/1"})
	}
	m.publishIdle(loadSessionRecords())
	if reads != 2 {
		t.Errorf("%d reads for two sessions", reads)
	}
	since := uint64(now.UnixMicro())
	if u, s := user.props.GetMust(userIface, "IdleSinceHint"), seat.props.GetMust(seatIface, "IdleSinceHint"); u != since || s != since {
		t.Errorf("user busy since %v, seat since %v, want %d", u, s, since)
	}
	if m.lastIdle.idle || m.lastIdle.real != uint64(now.UnixMicro()) {
		t.Errorf("the machine's idleness is %+v, want busy since the terminals' %d", m.lastIdle, now.UnixMicro())
	}
}
