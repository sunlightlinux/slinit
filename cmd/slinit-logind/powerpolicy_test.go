package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/polkit"
)

// The power policy for users: polkit's defaults for org.freedesktop.login1,
// judged on the session of the calling process. These cases build the
// sessions, the foreground VT and the caller's pid by hand, so each
// condition the rule depends on can be broken on its own.

// powerWorld is a machine with sessions on disk, a foreground VT, and bus
// names that map to a uid and a pid.
type powerWorld struct {
	t   *testing.T
	m   *manager
	uid map[dbus.Sender]uint32
	pid map[dbus.Sender]uint32
	ses map[uint32]string // pid -> session id
}

func newPowerWorld(t *testing.T, vt uint32) *powerWorld {
	t.Helper()
	orig := stateRoot
	stateRoot = t.TempDir()
	t.Cleanup(func() { stateRoot = orig })
	if err := os.MkdirAll(filepath.Join(stateRoot, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevVT := currentVT.Load()
	currentVT.Store(vt)
	t.Cleanup(func() { currentVT.Store(prevVT) })

	w := &powerWorld{t: t, m: &manager{inhibitors: newInhibitRegistry()},
		uid: map[dbus.Sender]uint32{}, pid: map[dbus.Sender]uint32{}, ses: map[uint32]string{}}
	ou, op, os_ := senderUID, senderProc, sessionOfProc
	senderUID = func(_ *manager, s dbus.Sender) (uint32, error) {
		if u, ok := w.uid[s]; ok {
			return u, nil
		}
		return 0, errors.New("no such name")
	}
	senderProc = func(_ *manager, s dbus.Sender) (callerProc, error) {
		if p, ok := w.pid[s]; ok {
			return callerProc{pid: p}, nil
		}
		return callerProc{}, errors.New("no such name")
	}
	sessionOfProc = func(p callerProc) string { return w.ses[p.pid] }
	t.Cleanup(func() { senderUID, senderProc, sessionOfProc = ou, op, os_ })
	fixedCapability(t, "yes")
	return w
}

// session writes a session record.
func (w *powerWorld) session(rec SessionRecord) {
	w.t.Helper()
	if err := writeJSONAtomic(sessionFile(rec.ID), rec); err != nil {
		w.t.Fatal(err)
	}
}

// caller registers a bus name for uid whose process (pid) lives in session
// id ("" for none).
func (w *powerWorld) caller(name dbus.Sender, uid, pid uint32, id string) dbus.Sender {
	w.uid[name], w.pid[name] = uid, pid
	if id != "" {
		w.ses[pid] = id
	}
	return name
}

// The user of the foreground session on seat0 may power off, reboot and
// sleep — what a desktop's power menu needs — but not halt, which polkit
// keeps for administrators even in the active session.
func TestActiveLocalUserMayPowerOffButNotHalt(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, TTY: "tty2"})
	a := w.caller(":1.desk", 1000, 4242, "c2")

	for _, what := range []string{"poweroff", "reboot", "Suspend", "Hibernate", "HybridSleep", "SuspendThenHibernate", "Sleep"} {
		if err := w.m.mayPower(a, what); err != nil {
			t.Errorf("%s from the active local user: refused: %v", what, err)
		}
	}
	if got, _ := w.m.CanPowerOff(a); got != "yes" {
		t.Errorf("CanPowerOff = %q, want yes", got)
	}
	if got, _ := w.m.CanSuspend(a); got != "yes" {
		t.Errorf("CanSuspend = %q, want yes", got)
	}
	if got, _ := w.m.CanHalt(a); got != "no" {
		t.Errorf("CanHalt = %q, want no", got)
	}
	if !denied(w.m.Halt(a, dbus.Message{}, false)) || !denied(w.m.HaltWithFlags(a, dbus.Message{}, 0)) {
		t.Error("Halt from a user must be refused")
	}
}

// The login screen powers the machine off through the same rule: the
// greeter's session is the active local one.
func TestGreeterMayPowerOff(t *testing.T) {
	w := newPowerWorld(t, 1)
	w.session(SessionRecord{ID: "c1", UserID: 120, SeatID: "seat0", VTNr: 1, TTY: "tty1", Class: "greeter"})
	g := w.caller(":1.gdm", 120, 900, "c1")
	if err := w.m.mayPower(g, "poweroff"); err != nil {
		t.Errorf("greeter refused: %v", err)
	}
}

// Every condition broken on its own is a refusal, for the action and for
// the query that predicts it.
func TestUserPowerRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(w *powerWorld) dbus.Sender
	}{
		{"session in the background", func(w *powerWorld) dbus.Sender {
			w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
			w.session(SessionRecord{ID: "c3", UserID: 1001, SeatID: "seat0", VTNr: 3})
			return w.caller(":1.a", 1000, 10, "c2") // VT 3 is in front
		}},
		{"remote session", func(w *powerWorld) dbus.Sender {
			w.session(SessionRecord{ID: "c4", UserID: 1000, Remote: true, RemoteHost: "203.0.113.9"})
			return w.caller(":1.a", 1000, 10, "c4")
		}},
		{"remote session that claims a seat", func(w *powerWorld) dbus.Sender {
			w.session(SessionRecord{ID: "c3", UserID: 1000, SeatID: "seat0", VTNr: 3, Remote: true})
			return w.caller(":1.a", 1000, 10, "c3")
		}},
		{"session with no seat", func(w *powerWorld) dbus.Sender {
			w.session(SessionRecord{ID: "c5", UserID: 1000})
			return w.caller(":1.a", 1000, 10, "c5")
		}},
		// seatFromTTY only assigns seat0 for a ttyN, so a pts session sent
		// with an explicit vtnr is stored seatless but on the foreground VT.
		// The foreground check alone would let it through; the seat check
		// is what stops it.
		{"seatless session claiming the foreground VT", func(w *powerWorld) dbus.Sender {
			w.session(SessionRecord{ID: "c6", UserID: 1000, VTNr: 3, TTY: "pts/0"})
			return w.caller(":1.a", 1000, 10, "c6")
		}},
		{"process in no session", func(w *powerWorld) dbus.Sender {
			w.session(SessionRecord{ID: "c3", UserID: 1000, SeatID: "seat0", VTNr: 3})
			return w.caller(":1.a", 1000, 10, "")
		}},
		{"process in another user's active session", func(w *powerWorld) dbus.Sender {
			w.session(SessionRecord{ID: "c3", UserID: 1001, SeatID: "seat0", VTNr: 3})
			return w.caller(":1.a", 1000, 10, "c3")
		}},
		{"caller pid unknown", func(w *powerWorld) dbus.Sender {
			w.session(SessionRecord{ID: "c3", UserID: 1000, SeatID: "seat0", VTNr: 3})
			w.uid[":1.a"] = 1000
			return ":1.a"
		}},
		{"caller uid unknown", func(w *powerWorld) dbus.Sender {
			return ":1.vanished"
		}},
		{"session file gone", func(w *powerWorld) dbus.Sender {
			return w.caller(":1.a", 1000, 10, "c9")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newPowerWorld(t, 3)
			s := c.setup(w)
			if !denied(w.m.PowerOff(s, dbus.Message{}, false)) {
				t.Error("PowerOff not refused")
			}
			if !denied(w.m.Suspend(s, dbus.Message{}, false)) {
				t.Error("Suspend not refused")
			}
			if got, _ := w.m.CanPowerOff(s); got != "no" {
				t.Errorf("CanPowerOff = %q, want no", got)
			}
		})
	}
}

// With the foreground VT unknown nothing proves the session is in front,
// so the user is refused even though, for display, such a session is
// called active.
func TestUserPowerRefusedWhenForegroundUnknown(t *testing.T) {
	w := newPowerWorld(t, 0)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
	a := w.caller(":1.a", 1000, 10, "c2")
	if !sessionIsActive(SessionRecord{SeatID: "seat0", VTNr: 2}) {
		t.Fatal("precondition: with the VT unknown the display rule calls it active")
	}
	if !denied(w.m.PowerOff(a, dbus.Message{}, false)) {
		t.Error("PowerOff granted with the foreground unknown")
	}
}

// A block lock is honoured for users: overriding one is polkit's
// -ignore-inhibit, which is auth_admin_keep. It covers only its class.
func TestUserPowerHonoursBlockInhibitors(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
	a := w.caller(":1.a", 1000, 10, "c2")

	f, _, err := w.m.inhibitors.add("shutdown", "backup", "copying", "block", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if !blockedByLock(w.m.PowerOff(a, dbus.Message{}, false)) || !blockedByLock(w.m.Reboot(a, dbus.Message{}, false)) {
		t.Error("power-off/reboot granted over a shutdown block lock")
	}
	if got, _ := w.m.CanPowerOff(a); got != "no" {
		t.Errorf("CanPowerOff over a block lock = %q, want no", got)
	}
	if err := w.m.mayPower(a, "Suspend"); err != nil {
		t.Errorf("a shutdown lock must not block sleep: %v", err)
	}

	g, _, err := w.m.inhibitors.add("sleep", "player", "watching", "delay", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if err := w.m.mayPower(a, "Suspend"); err != nil {
		t.Errorf("a delay lock is not a refusal: %v", err)
	}
}

// fakePolkit answers for polkitd: answer(action) gives (authorized,
// challenge, err), and every question asked is recorded with whether it
// allowed interaction.
type fakePolkit struct {
	asked  []string
	answer func(action string) (bool, bool, error)
}

func (w *powerWorld) polkitd(answer func(action string) (bool, bool, error)) *fakePolkit {
	f := &fakePolkit{answer: answer}
	w.m.polkit = &polkit.Checker{
		UID: func(s dbus.Sender) (uint32, error) { return w.uid[s], nil },
		Check: func(_ dbus.Sender, action string, _ map[string]string, interactive bool) (bool, bool, error) {
			q := action
			if interactive {
				q += " (interactive)"
			}
			f.asked = append(f.asked, q)
			return f.answer(action)
		},
	}
	return f
}

const powerOffAction = "org.freedesktop.login1.power-off"

// polkitd decides, both ways: a rule that refuses reboot to the active
// local user is obeyed, and so is one that lets an ssh user power off,
// which the built-in rule would refuse.
func TestPowerFollowsPolkitRules(t *testing.T) {
	w := newPowerWorld(t, 2)
	fixedCapability(t, "yes")
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
	desk := w.caller(":1.desk", 1000, 10, "c2")

	f := w.polkitd(func(string) (bool, bool, error) { return false, false, nil })
	if err := w.m.authorizePower(desk, "reboot", false, false); !denied(err) {
		t.Errorf("reboot with polkit refusing: %v, want AccessDenied", err)
	}
	if got, _ := w.m.CanReboot(desk); got != "no" {
		t.Errorf("CanReboot with polkit refusing = %q, want no", got)
	}
	if len(f.asked) == 0 || f.asked[0] != "org.freedesktop.login1.reboot" {
		t.Errorf("asked %v, want org.freedesktop.login1.reboot", f.asked)
	}

	w.session(SessionRecord{ID: "c7", UserID: 1001, Remote: true, Class: "user"})
	ssh := w.caller(":1.ssh", 1001, 77, "c7")
	if w.m.mayPower(ssh, "poweroff") == nil {
		t.Fatal("the built-in rule lets an ssh user power off; the case proves nothing")
	}
	w.polkitd(func(string) (bool, bool, error) { return true, false, nil })
	if err := w.m.authorizePower(ssh, "poweroff", false, false); err != nil {
		t.Errorf("poweroff with polkit allowing: %v", err)
	}
	if got, _ := w.m.CanPowerOff(ssh); got != "yes" {
		t.Errorf("CanPowerOff with polkit allowing = %q, want yes", got)
	}
}

// Which action is asked: the -multiple-sessions form when another user is
// logged in (a greeter does not count), the -ignore-inhibit form under a
// block lock, the plain one otherwise; and the sleep calls' actions.
func TestPowerAsksSystemdsActions(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
	w.session(SessionRecord{ID: "c1", UserID: 120, SeatID: "seat0", VTNr: 1, Class: "greeter"})
	a := w.caller(":1.a", 1000, 10, "c2")
	f := w.polkitd(func(string) (bool, bool, error) { return true, false, nil })

	for what, want := range map[string]string{
		"poweroff": powerOffAction, "halt": "org.freedesktop.login1.halt",
		"Suspend": "org.freedesktop.login1.suspend", "Sleep": "org.freedesktop.login1.suspend",
		"Hibernate": "org.freedesktop.login1.hibernate", "HybridSleep": "org.freedesktop.login1.hibernate",
		"SuspendThenHibernate": "org.freedesktop.login1.hibernate",
	} {
		f.asked = nil
		if err := w.m.authorizePower(a, what, false, false); err != nil || len(f.asked) != 1 || f.asked[0] != want {
			t.Errorf("%s: %v, asked %v, want [%s]", what, err, f.asked, want)
		}
	}

	w.session(SessionRecord{ID: "c3", UserID: 1002, Class: "user"})
	f.asked = nil
	if err := w.m.authorizePower(a, "poweroff", true, false); err != nil ||
		len(f.asked) != 1 || f.asked[0] != powerOffAction+"-multiple-sessions (interactive)" {
		t.Errorf("another user logged in: %v, asked %v", err, f.asked)
	}

	lock, _, err := w.m.inhibitors.add("shutdown", "backup", "copying", "block", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	// systemd 257: without SD_LOGIND_SKIP_INHIBITORS a block lock refuses
	// outright, root included, and polkitd is not asked.
	f.asked = nil
	if err := w.m.authorizePower(a, "poweroff", false, false); !blockedByLock(err) || len(f.asked) != 0 {
		t.Errorf("a block lock without the skip flag: %v, asked %v", err, f.asked)
	}
	root := w.caller(":1.root", 0, 1, "")
	if err := w.m.authorizePower(root, "poweroff", false, false); !blockedByLock(err) {
		t.Errorf("root over a block lock without the skip flag: %v", err)
	}
	// With it, overriding is polkit's -ignore-inhibit, and root may.
	f.asked = nil
	_ = w.m.authorizePower(a, "poweroff", false, true)
	if len(f.asked) != 2 || f.asked[0] != powerOffAction+"-multiple-sessions" ||
		f.asked[1] != powerOffAction+"-ignore-inhibit" {
		t.Errorf("others logged in and a block lock: asked %v", f.asked)
	}
	if err := w.m.authorizePower(root, "poweroff", false, true); err != nil {
		t.Errorf("root refused with the skip flag: %v", err)
	}
}

func blockedByLock(err *dbus.Error) bool {
	return err != nil && err.Name == "org.freedesktop.login1.BlockedByInhibitorLock"
}

// The *WithFlags calls check their flags as systemd does and pick kexec
// or soft-reboot for a reboot that asks for one.
func TestPowerFlags(t *testing.T) {
	for _, c := range []struct {
		verb  string
		flags uint64
		want  string
		bad   bool
	}{
		{"reboot", 0, "reboot", false},
		{"reboot", sdLogindRebootViaKexec, "kexec", false},
		{"reboot", sdLogindSoftReboot, "soft-reboot", false},
		{"reboot", sdLogindSoftRebootIfNextrootSet, "reboot", false},
		{"reboot", sdLogindSkipInhibitors | sdLogindInteractive, "reboot", false},
		{"reboot", sdLogindRebootViaKexec | sdLogindSoftReboot, "", true},
		{"poweroff", sdLogindRebootViaKexec, "", true},
		{"Suspend", sdLogindSoftRebootIfNextrootSet, "", true},
		{"poweroff", 1 << 20, "", true},
	} {
		got, err := powerFlags(c.verb, c.flags)
		if (err != nil) != c.bad || got != c.want {
			t.Errorf("powerFlags(%s, %#x) = %q, %v", c.verb, c.flags, got, err)
		}
	}
}

// A refusal that an agent could turn round is InteractiveAuthorizationRequired
// when the caller did not allow interaction, and a refused -ignore-inhibit
// is systemd's BlockedByInhibitorLock. The WithFlags calls pass
// SD_LOGIND_INTERACTIVE through.
func TestPowerPolkitRefusals(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
	a := w.caller(":1.a", 1000, 10, "c2")
	f := w.polkitd(func(string) (bool, bool, error) { return false, true, nil })

	err := w.m.authorizePower(a, "halt", false, false)
	if err == nil || err.Name != "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired" {
		t.Errorf("challenge, not interactive: %v", err)
	}
	f.asked = nil
	_ = w.m.HaltWithFlags(a, dbus.Message{Flags: dbus.FlagAllowInteractiveAuthorization}, 0)
	if len(f.asked) != 1 || f.asked[0] != "org.freedesktop.login1.halt (interactive)" {
		t.Errorf("HaltWithFlags(INTERACTIVE) asked %v", f.asked)
	}
	f.asked = nil
	_ = w.m.Halt(a, dbus.Message{}, true)
	if len(f.asked) != 1 || f.asked[0] != "org.freedesktop.login1.halt (interactive)" {
		t.Errorf("Halt(true) asked %v", f.asked)
	}

	lock, _, lerr := w.m.inhibitors.add("sleep", "player", "watching", "block", 0, 1)
	if lerr != nil {
		t.Fatal(lerr)
	}
	defer lock.Close()
	w.polkitd(func(string) (bool, bool, error) { return false, false, nil })
	err = w.m.authorizePower(a, "Suspend", true, false)
	if err == nil || err.Name != "org.freedesktop.login1.BlockedByInhibitorLock" {
		t.Errorf("refused over a block lock: %v, want BlockedByInhibitorLock", err)
	}
}

// Without an answer from polkitd — not on the bus, or the actions not
// installed — the built-in rule decides, so the power menu keeps working.
func TestPowerWithoutPolkitdFallsBack(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
	w.session(SessionRecord{ID: "c7", UserID: 1001, Remote: true, Class: "user"})
	desk := w.caller(":1.desk", 1000, 10, "c2")
	ssh := w.caller(":1.ssh", 1001, 77, "c7")
	w.polkitd(func(string) (bool, bool, error) {
		return false, false, dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"}
	})
	if err := w.m.authorizePower(desk, "poweroff", false, false); err != nil {
		t.Errorf("active local user without polkitd: %v", err)
	}
	if err := w.m.authorizePower(ssh, "poweroff", false, false); !denied(err) {
		t.Errorf("ssh user without polkitd: %v, want AccessDenied", err)
	}
	if got, _ := w.m.CanPowerOff(desk); got != "yes" {
		t.Errorf("CanPowerOff without polkitd = %q, want yes", got)
	}
	if got, _ := w.m.CanPowerOff(ssh); got != "no" {
		t.Errorf("CanPowerOff (ssh) without polkitd = %q, want no", got)
	}
}

// polkitd there but not answering — a prompt left to the timeout, an
// error of its own — refuses: only its absence lets the built-in rule
// decide, as in systemd. Otherwise an active local user whom a site rule
// asks for a password gets the operation by ignoring the prompt.
func TestPowerPolkitdFailureRefuses(t *testing.T) {
	for _, perr := range []error{context.DeadlineExceeded, dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}, errors.New("boom")} {
		w := newPowerWorld(t, 2)
		fixedCapability(t, "yes")
		w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
		desk := w.caller(":1.desk", 1000, 10, "c2")
		w.polkitd(func(string) (bool, bool, error) { return false, false, perr })
		if err := w.m.authorizePower(desk, "poweroff", false, true); !denied(err) {
			t.Errorf("%v: PowerOff %v, want AccessDenied", perr, err)
		}
		if err := w.m.authorizeCancel(desk, "poweroff", false); !denied(err) {
			t.Errorf("%v: CancelScheduledShutdown %v, want AccessDenied", perr, err)
		}
		if err := w.m.authorizeAction(desk, "org.freedesktop.login1.set-reboot-to-firmware-setup", "SetRebootToFirmwareSetup", true); !denied(err) {
			t.Errorf("%v: firmware setup %v, want AccessDenied", perr, err)
		}
		// Can* says so, rather than "yes" for a call that is refused.
		if got, _ := w.m.CanPowerOff(desk); got != "no" {
			t.Errorf("%v: CanPowerOff %q, want no", perr, got)
		}
		if got, _ := w.m.CanRebootToFirmwareSetup(desk); got != "no" && got != "na" {
			t.Errorf("%v: CanRebootToFirmwareSetup %q, want no", perr, got)
		}
	}
}

// Can* combines the answers as systemd 262 does.
func TestCanPowerOffAnswersLikeSystemd(t *testing.T) {
	type ans struct{ ok, challenge bool }
	cases := []struct {
		name             string
		others, blocked  bool
		plain, multi, ii ans
		want             string
	}{
		{"allowed", false, false, ans{true, false}, ans{}, ans{}, "yes"},
		{"refused", false, false, ans{false, false}, ans{}, ans{}, "no"},
		{"needs a password", false, false, ans{false, true}, ans{}, ans{}, "challenge"},
		{"others: allowed", true, false, ans{true, false}, ans{true, false}, ans{}, "yes"},
		{"others: password", true, false, ans{true, false}, ans{false, true}, ans{}, "challenge"},
		{"others: refused", true, false, ans{true, false}, ans{false, false}, ans{}, "no"},
		{"others: no stays no", true, false, ans{false, false}, ans{false, true}, ans{}, "no"},
		{"lock: overridable", false, true, ans{true, false}, ans{}, ans{false, true}, "inhibited"},
		{"lock: not overridable", false, true, ans{true, false}, ans{}, ans{false, false}, "inhibitor-blocked"},
		{"lock: password and blocked", false, true, ans{false, true}, ans{}, ans{false, false}, "challenge-inhibitor-blocked"},
		{"lock: allowed to override", false, true, ans{true, false}, ans{}, ans{true, false}, "yes"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := newPowerWorld(t, 2)
			w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
			a := w.caller(":1.a", 1000, 10, "c2")
			if c.others {
				w.session(SessionRecord{ID: "c3", UserID: 1002, Class: "user"})
			}
			if c.blocked {
				lock, _, err := w.m.inhibitors.add("shutdown", "x", "y", "block", 0, 1)
				if err != nil {
					t.Fatal(err)
				}
				defer lock.Close()
			}
			w.polkitd(func(action string) (bool, bool, error) {
				switch action {
				case powerOffAction:
					return c.plain.ok, c.plain.challenge, nil
				case powerOffAction + "-multiple-sessions":
					return c.multi.ok, c.multi.challenge, nil
				case powerOffAction + "-ignore-inhibit":
					return c.ii.ok, c.ii.challenge, nil
				}
				t.Errorf("asked about %s", action)
				return false, false, nil
			})
			if got, _ := w.m.CanPowerOff(a); got != c.want {
				t.Errorf("CanPowerOff = %q, want %q", got, c.want)
			}
		})
	}
}

// Every power and sleep method hands polkit the caller's wish to be asked
// for a password: the old ones from their boolean, the WithFlags ones from
// SD_LOGIND_INTERACTIVE. polkitd refuses here, so nothing is carried out.
func TestEveryPowerMethodPassesInteractive(t *testing.T) {
	w := newPowerWorld(t, 2)
	fixedCapability(t, "yes") // Sleep picks its operation first
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, Class: "user"})
	a := w.caller(":1.a", 1000, 10, "c2")
	f := w.polkitd(func(string) (bool, bool, error) { return false, false, nil })
	calls := map[string]func(bool) *dbus.Error{
		"PowerOff":             func(i bool) *dbus.Error { return w.m.PowerOff(a, dbus.Message{}, i) },
		"Reboot":               func(i bool) *dbus.Error { return w.m.Reboot(a, dbus.Message{}, i) },
		"Halt":                 func(i bool) *dbus.Error { return w.m.Halt(a, dbus.Message{}, i) },
		"Suspend":              func(i bool) *dbus.Error { return w.m.Suspend(a, dbus.Message{}, i) },
		"Hibernate":            func(i bool) *dbus.Error { return w.m.Hibernate(a, dbus.Message{}, i) },
		"HybridSleep":          func(i bool) *dbus.Error { return w.m.HybridSleep(a, dbus.Message{}, i) },
		"SuspendThenHibernate": func(i bool) *dbus.Error { return w.m.SuspendThenHibernate(a, dbus.Message{}, i) },
	}
	flag := func(i bool) uint64 {
		if i {
			return sdLogindInteractive
		}
		return 0
	}
	withFlags := map[string]func(uint64) *dbus.Error{
		"PowerOffWithFlags":             func(f uint64) *dbus.Error { h, f := asHeader(f); return w.m.PowerOffWithFlags(a, h, f) },
		"RebootWithFlags":               func(f uint64) *dbus.Error { h, f := asHeader(f); return w.m.RebootWithFlags(a, h, f) },
		"HaltWithFlags":                 func(f uint64) *dbus.Error { h, f := asHeader(f); return w.m.HaltWithFlags(a, h, f) },
		"SuspendWithFlags":              func(f uint64) *dbus.Error { h, f := asHeader(f); return w.m.SuspendWithFlags(a, h, f) },
		"HibernateWithFlags":            func(f uint64) *dbus.Error { h, f := asHeader(f); return w.m.HibernateWithFlags(a, h, f) },
		"HybridSleepWithFlags":          func(f uint64) *dbus.Error { h, f := asHeader(f); return w.m.HybridSleepWithFlags(a, h, f) },
		"SuspendThenHibernateWithFlags": func(f uint64) *dbus.Error { h, f := asHeader(f); return w.m.SuspendThenHibernateWithFlags(a, h, f) },
		"Sleep":                         func(f uint64) *dbus.Error { h, f := asHeader(f); return w.m.Sleep(a, h, f) },
	}
	for _, interactive := range []bool{false, true} {
		check := func(name string, err *dbus.Error) {
			t.Helper()
			if !denied(err) {
				t.Errorf("%s(%v): %v, want a refusal", name, interactive, err)
			}
			if len(f.asked) != 1 || strings.HasSuffix(f.asked[0], " (interactive)") != interactive {
				t.Errorf("%s(%v) asked %v", name, interactive, f.asked)
			}
			f.asked = nil
		}
		for name, call := range calls {
			check(name, call(interactive))
		}
		for name, call := range withFlags {
			check(name, call(flag(interactive)))
		}
	}
}

// Root is never polkitd's to decide, as before.
func TestRootPowerSkipsPolkit(t *testing.T) {
	w := newPowerWorld(t, 2)
	root := w.caller(":1.root", 0, 1, "")
	f := w.polkitd(func(string) (bool, bool, error) { return false, false, nil })
	if err := w.m.authorizePower(root, "halt", false, false); err != nil {
		t.Errorf("root refused: %v", err)
	}
	if got, _ := w.m.CanHalt(root); got != "yes" {
		t.Errorf("CanHalt for root = %q, want yes", got)
	}
	if len(f.asked) != 0 {
		t.Errorf("polkitd asked about root: %v", f.asked)
	}
}

// SKIP_INHIBITORS takes a sleep past a block lock (root here), not only
// past authorization; without it the lock refuses; kexec scheduled
// through ScheduleShutdown's types meets the reboot's lock rule.
func TestSkipInhibitorsReachesSleep(t *testing.T) {
	w := newPowerWorld(t, 2)
	stubSlinitctl(t, 0)
	root := w.caller(":1.root", 0, 1, "")
	lock, _, err := w.m.inhibitors.add("sleep", "burner", "writing a disc", "block", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := w.m.SuspendWithFlags(root, dbus.Message{}, 0); err == nil {
		t.Error("suspend went through a sleep block lock without the skip flag")
	}
	if err := w.m.SuspendWithFlags(root, dbus.Message{}, sdLogindSkipInhibitors); err != nil {
		t.Errorf("suspend with SKIP_INHIBITORS as root: %v", err)
	}

	shut, _, err := w.m.inhibitors.add("shutdown", "backup", "copying", "block", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer shut.Close()
	if err := w.m.authorizePower(root, "kexec", false, false); !blockedByLock(err) {
		t.Errorf("kexec past a shutdown block lock: %v", err)
	}
	if err := w.m.authorizePower(root, "reboot", false, true); err != nil {
		t.Errorf("cancel's check (skip) refused: %v", err)
	}
}

// Cancelling a scheduled shutdown ignores block locks for a desktop user
// too: polkit is asked the plain action only, and the built-in rule does
// not look at locks.
func TestCancelIgnoresLocksForUsers(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
	a := w.caller(":1.a", 1000, 10, "c2")
	lock, _, err := w.m.inhibitors.add("shutdown", "backup", "copying", "block", 0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := w.m.authorizeCancel(a, "reboot", false); err != nil {
		t.Errorf("without polkit, the active user's cancel: %v", err)
	}
	f := w.polkitd(func(action string) (bool, bool, error) { return action == "org.freedesktop.login1.reboot", false, nil })
	if err := w.m.authorizeCancel(a, "reboot", false); err != nil || len(f.asked) != 1 || f.asked[0] != "org.freedesktop.login1.reboot" {
		t.Errorf("with polkit: %v, asked %v", err, f.asked)
	}
}

// block-weak (systemd 257): it does not stop its holder's own user, nor
// root unless root asks for the check (ROOT_CHECK_INHIBITORS); keys and
// Can* still see it as a block.
func TestBlockWeak(t *testing.T) {
	w := newPowerWorld(t, 2)
	stubSlinitctl(t, 0)
	root := w.caller(":1.root", 0, 1, "")
	lock, _, err := w.m.inhibitors.add("sleep", "player", "playing", "block-weak", 1000, 50)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := w.m.SuspendWithFlags(root, dbus.Message{}, 0); err != nil {
		t.Errorf("root past a block-weak lock: %v", err)
	}
	w.m.mu.Lock()
	w.m.sleeping = false
	w.m.mu.Unlock()
	if err := w.m.SuspendWithFlags(root, dbus.Message{}, sdLogindRootCheckInhibitors); !blockedByLock(err) {
		t.Errorf("root with ROOT_CHECK past a block-weak lock: %v", err)
	}
	if in, strong := w.m.inhibitors.blockedFor("sleep", 1000); in != nil || strong {
		t.Error("a block-weak lock stopped its own user")
	}
	if in, _ := w.m.inhibitors.blockedFor("sleep", 1001); in == nil {
		t.Error("a block-weak lock did not apply to another user")
	}
	if w.m.inhibitors.blockedBy("sleep") == nil {
		t.Error("keys and the idle action must still see the weak lock")
	}
	if got := w.m.inhibitors.inhibitedClasses("block-weak"); got != "sleep" {
		t.Errorf("BlockWeakInhibited = %q", got)
	}
}

// The *WithFlags calls take interactivity from the message header, as
// systemd's do: GNOME, KDE and gdm set ALLOW_INTERACTIVE_AUTHORIZATION
// there, not bit 63 of the flags.
func TestWithFlagsReadsTheHeader(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
	a := w.caller(":1.a", 1000, 10, "c2")
	f := w.polkitd(func(string) (bool, bool, error) { return false, true, nil })
	msg := dbus.Message{Flags: dbus.FlagAllowInteractiveAuthorization}
	_ = w.m.HaltWithFlags(a, msg, 0)
	if len(f.asked) == 0 || !strings.HasSuffix(f.asked[0], "(interactive)") {
		t.Errorf("header's interactive flag not passed to polkit: %v", f.asked)
	}
	f.asked = nil
	_ = w.m.HaltWithFlags(a, dbus.Message{}, 0)
	if len(f.asked) == 0 || strings.HasSuffix(f.asked[0], "(interactive)") {
		t.Errorf("without the header flag: %v", f.asked)
	}
}

// asHeader turns the test's bit-63 shorthand for "interactive" into the
// header flag callers really send; bit 63 itself is refused on the wire.
func asHeader(f uint64) (dbus.Message, uint64) {
	if f&sdLogindInteractive != 0 {
		return dbus.Message{Flags: dbus.FlagAllowInteractiveAuthorization}, f &^ sdLogindInteractive
	}
	return dbus.Message{}, f
}

// Bit 63 from the caller is not a public flag, so it is refused.
func TestWireBit63Refused(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2})
	a := w.caller(":1.a", 1000, 10, "c2")
	err := w.m.HaltWithFlags(a, dbus.Message{}, sdLogindInteractive)
	if err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
		t.Errorf("bit 63 on the wire: %v", err)
	}
}
