package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/polkit"
)

// promptBus is a manager on a bus of the test's own, as uid 1001 with no
// session there sees it. polkitd wants a password for everything; a prompt
// it may put up is dismissed, which it answers with neither authorized nor
// challenge. So no call goes through.
func promptBus(t *testing.T) (w *powerWorld, asked func() []string, call func(path dbus.ObjectPath, member string, flags dbus.Flags, args ...any) string) {
	t.Helper()
	addr, _ := privateBus(t)
	srv, cli := busConnect(t, addr), busConnect(t, addr)
	w = newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, UserName: "alice", SeatID: "seat0", VTNr: 2, Class: "user"})
	if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000, Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	w.caller(dbus.Sender(cli.Names()[0]), 1001, 777, "")
	var mu sync.Mutex
	var qs []string
	w.m.polkit = &polkit.Checker{
		UID: func(dbus.Sender) (uint32, error) { return 1001, nil },
		Check: func(_ dbus.Sender, action string, _ map[string]string, interactive bool) (bool, bool, error) {
			mu.Lock()
			defer mu.Unlock()
			qs = append(qs, fmt.Sprintf("%s %v", strings.TrimPrefix(action, "org.freedesktop.login1."), interactive))
			return false, !interactive, nil
		},
	}
	// The self and auto objects stand for alice's session, user and seat.
	w.m.callerSessionFn = func(dbus.Sender, string) (SessionRecord, bool) {
		return SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0"}, true
	}
	w.m.conn = srv
	// Before the world's seams go back: the last call has been answered,
	// and this is what the race detector sees of it.
	t.Cleanup(func() { srv.Close() })
	for path, o := range map[dbus.ObjectPath]struct {
		recv  any
		iface string
	}{
		objPath:                {w.m, iface},
		sessionPath("c2"):      {&sessionObject{m: w.m, id: "c2"}, sessionIface},
		userPath(1000):         {&userObject{m: w.m, uid: 1000}, userIface},
		seatPath("seat0"):      {&seatObject{m: w.m, id: "seat0"}, seatIface},
		objPath + "/user/self": {&userAlias{m: w.m}, userIface},
		objPath + "/seat/self": {&seatAlias{m: w.m, name: "self"}, seatIface},
	} {
		if err := srv.Export(o.recv, path, o.iface); err != nil {
			t.Fatal(err)
		}
	}
	asked = func() []string {
		mu.Lock()
		defer mu.Unlock()
		q := qs
		qs = nil
		return q
	}
	call = func(path dbus.ObjectPath, member string, flags dbus.Flags, args ...any) string {
		// Object.Call drops the flag, so the message is made here.
		i := strings.LastIndexByte(member, '.')
		msg := &dbus.Message{Type: dbus.TypeMethodCall, Flags: flags, Body: args, Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldDestination: dbus.MakeVariant(srv.Names()[0]),
			dbus.FieldPath:        dbus.MakeVariant(path),
			dbus.FieldInterface:   dbus.MakeVariant(member[:i]),
			dbus.FieldMember:      dbus.MakeVariant(member[i+1:]),
		}}
		if len(args) > 0 {
			msg.Headers[dbus.FieldSignature] = dbus.MakeVariant(dbus.SignatureOf(args...))
		}
		err := (<-cli.Send(msg, make(chan *dbus.Call, 1)).Done).Err
		if e, ok := err.(dbus.Error); ok {
			return strings.TrimPrefix(e.Name, "org.freedesktop.DBus.Error.")
		}
		return fmt.Sprint(err)
	}
	return w, asked, call
}

// A caller allows a password prompt with a flag in the message header
// (busctl, loginctl and systemctl set it), which systemd honours for every
// method that asks polkit. Here the calls on sessions, users and seats, the
// VT switches and the scheduled shutdown did not look, and were refused as
// needing a prompt nobody put up. Without the flag none may be put up.
func TestCallsThatMayPrompt(t *testing.T) {
	_, asked, call := promptBus(t)
	fakeLoader(t, loaderFeatureEntryOnce|loaderFeatureTimeoutOnce, "a.conf")
	if err := os.WriteFile(efiVarPath("OsIndicationsSupported"), []byte{6, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0}, 0o644); err != nil {
		t.Fatal(err)
	}
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) { return ScheduledShutdown{Type: "reboot"}, true }
	t.Cleanup(func() { queryScheduledFn = old })
	ses, usr, seat := sessionPath("c2"), userPath(1000), seatPath("seat0")
	far := uint64(time.Now().Add(time.Hour).UnixMicro())
	for _, c := range []struct {
		path   dbus.ObjectPath
		member string
		action string
		args   []any
	}{
		{objPath, iface + ".TerminateSession", "manage", []any{"c2"}},
		{objPath, iface + ".TerminateUser", "manage", []any{uint32(1000)}},
		{objPath, iface + ".TerminateSeat", "manage", []any{"seat0"}},
		{objPath, iface + ".KillSession", "manage", []any{"c2", "leader", int32(15)}},
		{objPath, iface + ".KillUser", "manage", []any{uint32(1000), int32(15)}},
		{objPath, iface + ".LockSession", "lock-sessions", []any{"c2"}},
		{objPath, iface + ".UnlockSession", "lock-sessions", []any{"c2"}},
		{objPath, iface + ".LockSessions", "lock-sessions", nil},
		{objPath, iface + ".UnlockSessions", "lock-sessions", nil},
		{objPath, iface + ".ActivateSession", "chvt", []any{"c2"}},
		{objPath, iface + ".ActivateSessionOnSeat", "chvt", []any{"c2", "seat0"}},
		{objPath, iface + ".ScheduleShutdown", "power-off-multiple-sessions", []any{"poweroff", far}},
		{objPath, iface + ".CancelScheduledShutdown", "reboot", nil},
		{objPath, iface + ".SetRebootParameter", "set-reboot-parameter", []any{"x"}},
		{objPath, iface + ".SetRebootToFirmwareSetup", "set-reboot-to-firmware-setup", []any{true}},
		{objPath, iface + ".SetRebootToBootLoaderMenu", "set-reboot-to-boot-loader-menu", []any{uint64(0)}},
		{objPath, iface + ".SetRebootToBootLoaderEntry", "set-reboot-to-boot-loader-entry", []any{"a.conf"}},
		{ses, sessionIface + ".Terminate", "manage", nil},
		{ses, sessionIface + ".Kill", "manage", []any{"leader", int32(15)}},
		{ses, sessionIface + ".Lock", "lock-sessions", nil},
		{ses, sessionIface + ".Unlock", "lock-sessions", nil},
		{ses, sessionIface + ".Activate", "chvt", nil},
		{usr, userIface + ".Terminate", "manage", nil},
		{usr, userIface + ".Kill", "manage", []any{int32(15)}},
		{seat, seatIface + ".Terminate", "manage", nil},
		{seat, seatIface + ".ActivateSession", "chvt", []any{"c2"}},
		{seat, seatIface + ".SwitchTo", "chvt", []any{uint32(3)}},
		{seat, seatIface + ".SwitchToNext", "chvt", nil},
		{seat, seatIface + ".SwitchToPrevious", "chvt", nil},
		{objPath + "/user/self", userIface + ".Terminate", "manage", nil},
		{objPath + "/user/self", userIface + ".Kill", "manage", []any{int32(15)}},
		{objPath + "/seat/self", seatIface + ".Terminate", "manage", nil},
		{objPath + "/seat/self", seatIface + ".ActivateSession", "chvt", []any{"c2"}},
		{objPath + "/seat/self", seatIface + ".SwitchTo", "chvt", []any{uint32(3)}},
		{objPath + "/seat/self", seatIface + ".SwitchToNext", "chvt", nil},
		{objPath + "/seat/self", seatIface + ".SwitchToPrevious", "chvt", nil},
	} {
		name := string(c.path) + " " + c.member
		if got := call(c.path, c.member, 0, c.args...); got != "InteractiveAuthorizationRequired" {
			t.Errorf("%s: %s, want InteractiveAuthorizationRequired", name, got)
		}
		if got := asked(); !slices.Equal(got, []string{c.action + " false"}) {
			t.Errorf("%s: polkitd asked %q, want %s with no prompt", name, got, c.action)
		}
		// The prompt was dismissed: refused, and not for want of one.
		if got := call(c.path, c.member, dbus.FlagAllowInteractiveAuthorization, c.args...); got != "AccessDenied" {
			t.Errorf("%s with a prompt allowed: %s, want AccessDenied", name, got)
		}
		if got := asked(); !slices.Equal(got, []string{c.action + " true"}) {
			t.Errorf("%s with a prompt allowed: polkitd asked %q, want %s with one", name, got, c.action)
		}
	}
	if !fileExists(sessionFile("c2")) || !fileExists(userFile(1000)) {
		t.Error("a refused call ended alice's session")
	}
}

// The calls for the session itself, its controller or root ask no one in
// systemd, and the flag changes nothing about them.
func TestCallsThatNeverPrompt(t *testing.T) {
	_, asked, call := promptBus(t)
	ses := sessionPath("c2")
	for _, c := range []struct {
		path   dbus.ObjectPath
		member string
		args   []any
	}{
		{objPath, iface + ".ReleaseSession", []any{"c2"}},
		{objPath, iface + ".Reload", nil},
		{ses, sessionIface + ".TakeControl", []any{false}},
		{ses, sessionIface + ".TakeControl", []any{true}},
		{ses, sessionIface + ".ReleaseControl", nil},
		{ses, sessionIface + ".TakeDevice", []any{uint32(1), uint32(3)}},
		{ses, sessionIface + ".SetType", []any{"x11"}},
		{ses, sessionIface + ".SetClass", []any{"user"}},
		{ses, sessionIface + ".SetIdleHint", []any{true}},
		{ses, sessionIface + ".SetLockedHint", []any{true}},
		{ses, sessionIface + ".SetBrightness", []any{"leds", "x", uint32(1)}},
	} {
		plain := call(c.path, c.member, 0, c.args...)
		flagged := call(c.path, c.member, dbus.FlagAllowInteractiveAuthorization, c.args...)
		if q := asked(); len(q) != 0 {
			t.Errorf("%s: polkitd asked %q", c.member, q)
		}
		if plain != flagged {
			t.Errorf("%s: %s, with a prompt allowed %s", c.member, plain, flagged)
		}
	}
}

// Where a method has an argument for the prompt, the flag does as well.
func TestFlagBesideTheArgument(t *testing.T) {
	_, asked, call := promptBus(t)
	for _, c := range []struct {
		member string
		action string
		args   []any
	}{
		{"SetUserLinger", "set-user-linger", []any{uint32(1000), true}},
		{"PowerOff", "power-off-multiple-sessions", nil},
		{"Reboot", "reboot-multiple-sessions", nil},
		{"Halt", "halt-multiple-sessions", nil},
		{"Hibernate", "hibernate-multiple-sessions", nil},
		{"HybridSleep", "hibernate-multiple-sessions", nil},
	} {
		for _, arg := range []bool{false, true} {
			for _, flags := range []dbus.Flags{0, dbus.FlagAllowInteractiveAuthorization} {
				prompt, want := arg || flags != 0, "InteractiveAuthorizationRequired"
				if prompt {
					want = "AccessDenied"
				}
				got := call(objPath, iface+"."+c.member, flags, append(slices.Clone(c.args), arg)...)
				q := asked()
				if len(q) == 0 && strings.HasSuffix(got, "NotSupported") {
					continue // a sleep this machine does not have
				}
				if got != want || !slices.Equal(q, []string{fmt.Sprintf("%s %v", c.action, prompt)}) {
					t.Errorf("%s(%v), flags %d: %s, polkitd asked %q; want %s", c.member, arg, flags, got, q, want)
				}
			}
		}
	}
}

// whilePrompting answers yes to everything, after f has run.
func whilePrompting(w *powerWorld, f func(action string)) (asked *[]string) {
	asked = new([]string)
	w.m.polkit = &polkit.Checker{
		UID: func(dbus.Sender) (uint32, error) { return 1001, nil },
		Check: func(_ dbus.Sender, action string, _ map[string]string, _ bool) (bool, bool, error) {
			*asked = append(*asked, strings.TrimPrefix(action, "org.freedesktop.login1."))
			f(action)
			return true, false, nil
		},
	}
	return asked
}

var promptMsg = dbus.Message{Flags: dbus.FlagAllowInteractiveAuthorization}

// A prompt can stay up for a while, and the answer is for what was asked.
// A session that has ended, or whose id is another user's by then, is not
// touched, nor brought to the front through a seat it has left.
func TestSessionGoneWhilePrompting(t *testing.T) {
	const noSession = "org.freedesktop.login1.NoSuchSession"
	first := SessionRecord{ID: "c2", UserID: 1000, UserName: "alice", SeatID: "seat0", Class: "user", CreatedAt: "t1"}
	other, moved, later := first, first, first
	other.UserID, other.UserName = 1002, "carol"
	later.CreatedAt = "t2"
	moved.SeatID = "seat1"
	for _, c := range []struct {
		what                  string
		now                   *SessionRecord
		wantVerb, wantToFront string
	}{
		{"ended", nil, noSession, noSession},
		{"another user's", &other, noSession, noSession},
		{"a later one of the same user", &later, noSession, noSession},
		{"on another seat", &moved, "", "org.freedesktop.login1.SessionNotOnSeat"},
		{"unchanged", &first, "", ""},
	} {
		for verb, want := range map[string]string{
			"lock": c.wantVerb, "kill": c.wantVerb, "terminate": c.wantVerb,
			"activate": c.wantToFront, "activate on seat": c.wantToFront,
		} {
			w := newPowerWorld(t, 2)
			w.session(first)
			bob := w.caller(":1.bob", 1001, 777, "")
			whilePrompting(w, func(string) {
				if c.now == nil {
					_ = os.Remove(sessionFile("c2"))
				} else {
					w.session(*c.now)
				}
			})
			var err *dbus.Error
			switch verb {
			case "lock":
				err = w.m.LockSession(bob, promptMsg, "c2")
			case "kill":
				// No leader to signal: past the checks that is the error.
				err = w.m.KillSession(bob, promptMsg, "c2", "leader", 15)
				if want == "" {
					want = "org.freedesktop.DBus.Error.Failed"
				}
			case "terminate":
				err = w.m.TerminateSession(bob, promptMsg, "c2")
			case "activate":
				err = w.m.ActivateSession(bob, promptMsg, "c2")
			case "activate on seat":
				err = w.m.ActivateSessionOnSeat(bob, promptMsg, "c2", "seat0")
			}
			got := ""
			if err != nil {
				got = err.Name
			}
			if got != want {
				t.Errorf("%s, %s: %q, want %q", c.what, verb, got, want)
			}
			if (c.now == &other || c.now == &later) && !fileExists(sessionFile("c2")) {
				t.Errorf("%s, %s: ended the session that has the id now", c.what, verb)
			}
		}
	}
}

// A user who has gone meanwhile is told as one, not as a success.
func TestUserGoneWhilePrompting(t *testing.T) {
	w := newPowerWorld(t, 2)
	bob := w.caller(":1.bob", 1001, 777, "")
	uo := &userObject{m: w.m, uid: 1000}
	whilePrompting(w, func(string) { _ = os.Remove(userFile(1000)) })
	for what, f := range map[string]func() *dbus.Error{
		"TerminateUser":  func() *dbus.Error { return w.m.TerminateUser(bob, promptMsg, 1000) },
		"KillUser":       func() *dbus.Error { return w.m.KillUser(bob, promptMsg, 1000, 15) },
		"User.Terminate": func() *dbus.Error { return uo.Terminate(bob, promptMsg) },
		"User.Kill":      func() *dbus.Error { return uo.Kill(bob, promptMsg, 15) },
	} {
		if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000, Name: "alice"}); err != nil {
			t.Fatal(err)
		}
		if err := f(); err == nil || err.Name != "org.freedesktop.login1.NoSuchUser" {
			t.Errorf("%s: %v, want NoSuchUser", what, err)
		}
	}
}

// Leave to cancel a reboot is not leave to cancel the power-off that took
// its place while the prompt was up: that is asked about too. One called
// off meanwhile is none.
func TestCancelOfAnotherShutdownWhilePrompting(t *testing.T) {
	now, there := "", false
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) { return ScheduledShutdown{Type: now}, there }
	t.Cleanup(func() { queryScheduledFn = old })
	for _, c := range []struct {
		then string
		want []string
	}{
		{"poweroff", []string{"reboot", "power-off"}},
		{"", []string{"reboot"}},
	} {
		w := newPowerWorld(t, 2)
		bob := w.caller(":1.bob", 1001, 777, "")
		now, there = "reboot", true
		asked := whilePrompting(w, func(action string) {
			if strings.HasSuffix(action, ".reboot") {
				now, there = c.then, c.then != ""
			} else {
				there = false // so that PID 1 is not asked
			}
		})
		if ok, err := w.m.CancelScheduledShutdown(bob, promptMsg); ok || err != nil {
			t.Errorf("then %q: %v, %v; want false", c.then, ok, err)
		}
		if !slices.Equal(*asked, c.want) {
			t.Errorf("then %q: polkitd asked %q, want %q", c.then, *asked, c.want)
		}
	}
}

// A prompt may stay up as long as it likes: no lock is held, and other
// calls are answered meanwhile.
func TestNoLockWhilePrompting(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, UserName: "alice", SeatID: "seat0", Class: "user"})
	if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000, Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	bob := w.caller(":1.bob", 1001, 777, "")
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) { return ScheduledShutdown{Type: "reboot"}, true }
	t.Cleanup(func() { queryScheduledFn = old })
	far := uint64(time.Now().Add(time.Hour).UnixMicro())
	seat := &seatObject{m: w.m, id: "seat0"}
	calls := map[string]func() *dbus.Error{
		"TerminateSession": func() *dbus.Error { return w.m.TerminateSession(bob, promptMsg, "c2") },
		"TerminateUser":    func() *dbus.Error { return w.m.TerminateUser(bob, promptMsg, 1000) },
		"TerminateSeat":    func() *dbus.Error { return w.m.TerminateSeat(bob, promptMsg, "seat0") },
		"LockSessions":     func() *dbus.Error { return w.m.LockSessions(bob, promptMsg) },
		"ActivateSession":  func() *dbus.Error { return w.m.ActivateSession(bob, promptMsg, "c2") },
		"SwitchTo":         func() *dbus.Error { return seat.SwitchTo(bob, promptMsg, 3) },
		"ScheduleShutdown": func() *dbus.Error { return w.m.ScheduleShutdown(bob, promptMsg, "poweroff", far) },
		"CancelScheduledShutdown": func() *dbus.Error {
			_, err := w.m.CancelScheduledShutdown(bob, promptMsg)
			return err
		},
	}
	for name, f := range calls {
		prompting := false
		w.m.polkit = &polkit.Checker{
			UID: func(dbus.Sender) (uint32, error) { return 1001, nil },
			Check: func(dbus.Sender, string, map[string]string, bool) (bool, bool, error) {
				prompting = true
				if !w.m.mu.TryLock() {
					t.Errorf("%s prompts with the manager locked", name)
				} else {
					w.m.mu.Unlock()
				}
				if !sessionMu.TryLock() {
					t.Errorf("%s prompts with the sessions locked", name)
				} else {
					sessionMu.Unlock()
				}
				return false, false, nil // dismissed
			},
		}
		if err := f(); !denied(err) || !prompting {
			t.Errorf("%s: %v, prompted %v", name, err, prompting)
		}
	}
}

// No password is asked for what cannot happen: a session with no seat or no
// VT has nothing to bring to the front, and a boot loader entry that is not
// there cannot be set. The answers are those of a call with no prompt, and of
// polkit's yes.
func TestNoPromptInVain(t *testing.T) {
	w, _, _ := promptBus(t)
	bob := w.caller(":1.bob", 1001, 777, "")
	w.session(SessionRecord{ID: "c5", UserID: 1000, Remote: true, Class: "user"})
	w.session(SessionRecord{ID: "c6", UserID: 1000, SeatID: "seat1", Class: "user"})
	fakeLoader(t, loaderFeatureEntryOnce, "a.conf")
	var asked []string
	grant := false
	w.m.polkit = &polkit.Checker{
		UID: func(dbus.Sender) (uint32, error) { return 1001, nil },
		Check: func(_ dbus.Sender, action string, _ map[string]string, interactive bool) (bool, bool, error) {
			asked = append(asked, fmt.Sprintf("%s %v", strings.TrimPrefix(action, "org.freedesktop.login1."), interactive))
			return grant, !grant && !interactive, nil
		},
	}
	const need = "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired"
	chvt := []string{"chvt false"}
	for _, c := range []struct {
		what            string
		call            func() *dbus.Error
		refused, agreed string
		asked           []string
	}{
		{"a session with no seat", func() *dbus.Error { return w.m.ActivateSession(bob, promptMsg, "c5") }, need, "", chvt},
		{"a session with no VT", func() *dbus.Error { return w.m.ActivateSession(bob, promptMsg, "c6") }, need, "", chvt},
		{"a session with no VT, through its seat",
			func() *dbus.Error { return w.m.ActivateSessionOnSeat(bob, promptMsg, "c6", "seat1") }, need, "", chvt},
		{"an entry that is not there", func() *dbus.Error { return w.m.SetRebootToBootLoaderEntry(bob, promptMsg, "b.conf") },
			"org.freedesktop.DBus.Error.NotSupported", "org.freedesktop.DBus.Error.NotSupported", nil},
		{"an entry that cannot be", func() *dbus.Error { return w.m.SetRebootToBootLoaderEntry(bob, promptMsg, "a b") },
			"org.freedesktop.DBus.Error.InvalidArgs", "org.freedesktop.DBus.Error.InvalidArgs", nil},
	} {
		for _, grant = range []bool{false, true} {
			asked = nil
			want, got := c.refused, ""
			if grant {
				want = c.agreed
			}
			if err := c.call(); err != nil {
				got = err.Name
			}
			if got != want || !slices.Equal(asked, c.asked) {
				t.Errorf("%s, polkit says %v: %q, asked %q; want %q, asked %q", c.what, grant, got, asked, want, c.asked)
			}
		}
	}
}

// With nobody there to put up the prompt (an ssh login with no agent),
// polkitd answers a call that allows one as it does any other: it would
// take a password. The caller hears that, as from systemd, and not that
// access is denied.
func TestPromptAllowedButNoAgent(t *testing.T) {
	everyPrompt(t, true, nil, "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired")
}

// Nor is a call refused for want of room for one more prompt told that it
// was denied.
func TestTooManyPrompts(t *testing.T) {
	everyPrompt(t, false, polkit.ErrTooManyWaiting, "org.freedesktop.DBus.Error.LimitsExceeded")
}

// everyPrompt makes calls that allow a prompt, with polkit's answer the
// same for each.
func everyPrompt(t *testing.T, challenge bool, checkErr error, want string) {
	t.Helper()
	w, _, _ := promptBus(t)
	bob := w.caller(":1.bob", 1001, 777, "")
	w.m.polkit = &polkit.Checker{
		UID: func(dbus.Sender) (uint32, error) { return 1001, nil },
		Check: func(dbus.Sender, string, map[string]string, bool) (bool, bool, error) {
			return false, challenge, checkErr
		},
	}
	old := queryScheduledFn
	queryScheduledFn = func() (ScheduledShutdown, bool) { return ScheduledShutdown{Type: "reboot"}, true }
	t.Cleanup(func() { queryScheduledFn = old })
	for name, f := range map[string]func() *dbus.Error{
		"TerminateSession": func() *dbus.Error { return w.m.TerminateSession(bob, promptMsg, "c2") },
		"KillUser":         func() *dbus.Error { return w.m.KillUser(bob, promptMsg, 1000, 15) },
		"ActivateSession":  func() *dbus.Error { return w.m.ActivateSession(bob, promptMsg, "c2") },
		"PowerOff":         func() *dbus.Error { return w.m.PowerOff(bob, promptMsg, false) },
		"RebootWithFlags":  func() *dbus.Error { return w.m.RebootWithFlags(bob, promptMsg, 0) },
		"CancelScheduledShutdown": func() *dbus.Error {
			_, err := w.m.CancelScheduledShutdown(bob, promptMsg)
			return err
		},
		"SetRebootParameter": func() *dbus.Error { return w.m.SetRebootParameter(bob, promptMsg, "x") },
		"Inhibit": func() *dbus.Error {
			_, err := w.m.Inhibit(bob, promptMsg, "shutdown", "me", "test", "block")
			return err
		},
	} {
		if err := f(); err == nil || err.Name != want {
			t.Errorf("%s: %v, want %s", name, err, want)
		}
	}
}

// leavingPolkitd says that everything takes a password and leaves the bus
// before its answer is out.
type leavingPolkitd struct {
	conn  *dbus.Conn
	asked chan uint32
}

func (p *leavingPolkitd) CheckAuthorization(_ struct {
	Kind    string
	Details map[string]dbus.Variant
}, _ string, _ map[string]string, flags uint32, _ string) (struct {
	Authorized, Challenge bool
	Details               map[string]string
}, *dbus.Error) {
	p.asked <- flags
	_, _ = p.conn.ReleaseName("org.freedesktop.PolicyKit1")
	return struct {
		Authorized, Challenge bool
		Details               map[string]string
	}{false, true, map[string]string{}}, nil
}

// Without polkitd the built-in rules decide, and let the active local user
// do a good deal. They do not once polkitd has said that it takes a
// password: that it has gone when the prompt is asked for is no yes.
func TestPolkitdGoneAfterItsChallenge(t *testing.T) {
	addr, _ := privateBus(t)
	srv, pkc := busConnect(t, addr), busConnect(t, addr)
	pk := &leavingPolkitd{conn: pkc, asked: make(chan uint32, 10)}
	if err := pkc.Export(pk, "/org/freedesktop/PolicyKit1/Authority", "org.freedesktop.PolicyKit1.Authority"); err != nil {
		t.Fatal(err)
	}
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, UserName: "alice", SeatID: "seat0", VTNr: 2, Class: "user"})
	desk := w.caller(":1.desk", 1000, 4242, "c2")
	w.m.polkit = polkit.New(srv)
	w.m.polkit.UID = func(dbus.Sender) (uint32, error) { return 1000, nil }
	for what, call := range map[string]func() *dbus.Error{
		"power-off":             func() *dbus.Error { return w.m.authorizePower(desk, "poweroff", true, false) },
		"firmware setup":        func() *dbus.Error { return w.m.authorizeAction(desk, firmwareSetupAction, "test", true) },
		"a block lock on sleep": func() *dbus.Error { return w.m.mayInhibit(desk, "sleep", "block", true) },
	} {
		if err := call(); err != nil {
			t.Fatalf("%s without polkitd: %v; the built-in rule should allow it", what, err)
		}
		if _, err := pkc.RequestName("org.freedesktop.PolicyKit1", 0); err != nil {
			t.Fatal(err)
		}
		if err := call(); !denied(err) {
			t.Errorf("%s, polkitd gone after its challenge: %v, want AccessDenied", what, err)
		}
		if len(pk.asked) != 1 || <-pk.asked != 0 {
			t.Errorf("%s: polkitd was not asked once, without a prompt", what)
		}
	}
}
