package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"testing"

	"github.com/godbus/dbus/v5"
)

// who may take a lock or set the wall message when polkitd cannot be
// asked: polkit's defaults, from systemd's org.freedesktop.login1.policy.
const (
	defAny   = "any"   // allow_any = yes
	defLocal = "local" // allow_inactive = allow_active = yes, allow_any not
	defRoot  = "root"  // auth_admin_keep throughout
)

// authzCall is one guarded call: how to make it, and the polkit action
// systemd asks about for it.
type authzCall struct {
	name   string
	action string
	def    string
	call   func(m *manager, s dbus.Sender, msg dbus.Message) *dbus.Error
}

func inhibitCall(what, mode, action, def string) authzCall {
	return authzCall{what + "/" + mode, action, def, func(m *manager, s dbus.Sender, msg dbus.Message) *dbus.Error {
		_, err := m.Inhibit(s, msg, what, "test", "matrix", mode)
		return err
	}}
}

var authzCalls = []authzCall{
	inhibitCall("shutdown", "block", "org.freedesktop.login1.inhibit-block-shutdown", defLocal),
	inhibitCall("shutdown", "block-weak", "org.freedesktop.login1.inhibit-block-shutdown", defLocal),
	inhibitCall("shutdown", "delay", "org.freedesktop.login1.inhibit-delay-shutdown", defAny),
	inhibitCall("sleep", "block", "org.freedesktop.login1.inhibit-block-sleep", defLocal),
	inhibitCall("sleep", "block-weak", "org.freedesktop.login1.inhibit-block-sleep", defLocal),
	inhibitCall("sleep", "delay", "org.freedesktop.login1.inhibit-delay-sleep", defAny),
	inhibitCall("idle", "block", "org.freedesktop.login1.inhibit-block-idle", defAny),
	inhibitCall("idle", "block-weak", "org.freedesktop.login1.inhibit-block-idle", defAny),
	inhibitCall("handle-power-key", "block", "org.freedesktop.login1.inhibit-handle-power-key", defLocal),
	inhibitCall("handle-suspend-key", "block", "org.freedesktop.login1.inhibit-handle-suspend-key", defLocal),
	inhibitCall("handle-hibernate-key", "block", "org.freedesktop.login1.inhibit-handle-hibernate-key", defLocal),
	inhibitCall("handle-lid-switch", "block", "org.freedesktop.login1.inhibit-handle-lid-switch", defLocal),
	inhibitCall("handle-reboot-key", "block", "org.freedesktop.login1.inhibit-handle-reboot-key", defLocal),
	{"SetWallMessage", "org.freedesktop.login1.set-wall-message", defRoot, func(m *manager, s dbus.Sender, msg dbus.Message) *dbus.Error {
		m.mu.Lock()
		m.wallMessage = "" // a change every time, so the question is asked
		m.mu.Unlock()
		return m.SetWallMessage(s, msg, "maintenance at noon", true)
	}},
}

// TestInhibitAndWallMessageAuthorizationMatrix: every caller x session x
// action x polkitd state. Inhibit applied polkit's defaults itself and
// never asked polkitd, so a site rule on org.freedesktop.login1.inhibit-*
// had no effect; SetWallMessage was root's alone where systemd asks
// set-wall-message.
func TestInhibitAndWallMessageAuthorizationMatrix(t *testing.T) {
	type caller struct {
		name  dbus.Sender
		root  bool
		local bool // a local session, in front or not
	}
	polkitds := []struct {
		name       string
		absent     bool
		ok, chall  bool
		err        error
		decidedBy  string // "polkit", "default" or "refused"
		wantDenied string // when polkit decides and refuses: the error name
	}{
		{name: "no polkitd", absent: true, decidedBy: "default"},
		// Only polkitd's absence lets the built-in defaults decide, as
		// systemd's bus_verify_polkit_async (bus_error_is_unknown_service);
		// any other failure — a prompt left for the 25 s timeout above
		// all — refuses.
		{name: "polkitd not on the bus", err: dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"}, decidedBy: "default"},
		{name: "polkitd name has no owner", err: &dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"}, decidedBy: "default"},
		{name: "polkitd timed out", err: context.DeadlineExceeded, decidedBy: "refused"},
		{name: "polkitd no reply", err: dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}, decidedBy: "refused"},
		{name: "polkitd failed", err: dbus.Error{Name: "org.freedesktop.PolicyKit1.Error.Failed"}, decidedBy: "refused"},
		{name: "a plain error naming ServiceUnknown", err: fmt.Errorf("org.freedesktop.DBus.Error.ServiceUnknown"), decidedBy: "refused"},
		{name: "polkitd yes", ok: true, decidedBy: "polkit"},
		{name: "polkitd no", decidedBy: "polkit", wantDenied: "org.freedesktop.DBus.Error.AccessDenied"},
		{name: "polkitd challenge", chall: true, decidedBy: "polkit", wantDenied: "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired"},
	}
	for _, pk := range polkitds {
		for _, interactive := range []bool{false, true} {
			for _, c := range authzCalls {
				w := newPowerWorld(t, 2)
				w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, TTY: "tty2"})
				w.session(SessionRecord{ID: "c3", UserID: 1001, SeatID: "seat0", VTNr: 3, TTY: "tty3"})
				w.session(SessionRecord{ID: "r1", UserID: 1002, Remote: true})
				callers := []caller{
					{w.caller(":1.desk", 1000, 4242, "c2"), false, true},  // active local
					{w.caller(":1.bg", 1001, 4343, "c3"), false, true},    // inactive local
					{w.caller(":1.ssh", 1002, 4444, "r1"), false, false},  // remote
					{w.caller(":1.daemon", 1003, 4545, ""), false, false}, // in no session
					{w.caller(":1.root", 0, 1, ""), true, false},          // root
				}
				var asked []string
				if !pk.absent {
					w.polkitd(nil)
					w.m.polkit.Check = func(s dbus.Sender, action string, d map[string]string, inter bool) (bool, bool, error) {
						q := action
						if inter {
							q += " (interactive)"
						}
						asked = append(asked, q)
						return pk.ok, pk.chall, pk.err
					}
				}
				msg := dbus.Message{}
				if interactive {
					msg.Flags = dbus.FlagAllowInteractiveAuthorization
				}
				for _, cl := range callers {
					asked = nil
					err := c.call(w.m, cl.name, msg)
					label := fmt.Sprintf("%s, interactive=%v, %s from %s", pk.name, interactive, c.name, cl.name)

					var want string // "" allowed, else the error name
					switch {
					case cl.root:
						want = ""
					case pk.decidedBy == "polkit":
						want = pk.wantDenied
						if pk.chall && interactive {
							want = "org.freedesktop.DBus.Error.AccessDenied"
						}
					case pk.decidedBy == "refused":
						want = "org.freedesktop.DBus.Error.AccessDenied"
					case c.def == defAny:
						want = ""
					case c.def == defLocal && cl.local:
						want = ""
					default:
						want = "org.freedesktop.DBus.Error.AccessDenied"
					}
					got := ""
					if err != nil {
						got = err.Name
					}
					if got != want {
						t.Errorf("%s: got %q, want %q (%v)", label, got, want, err)
					}

					// Who was asked, and how.
					q := c.action
					if interactive {
						q += " (interactive)"
					}
					switch {
					case cl.root || pk.absent:
						if len(asked) != 0 {
							t.Errorf("%s: polkitd asked %v, want nothing", label, asked)
						}
					default:
						if len(asked) != 1 || asked[0] != q {
							t.Errorf("%s: polkitd asked %v, want [%s]", label, asked, q)
						}
					}
				}
			}
		}
	}

	// A caller the bus cannot name is refused whatever polkitd says.
	w := newPowerWorld(t, 2)
	w.polkitd(func(string) (bool, bool, error) { return true, false, nil })
	for _, c := range authzCalls {
		if err := c.call(w.m, ":1.gone", dbus.Message{}); !denied(err) {
			t.Errorf("%s from an unknown caller: %v, want AccessDenied", c.name, err)
		}
	}
}

// A lock of several classes asks about each, once, and is refused if any
// is refused; arguments systemd rejects are rejected before polkitd is
// asked at all.
func TestInhibitAsksEachClass(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, TTY: "tty2"})
	desk := w.caller(":1.desk", 1000, 4242, "c2")
	f := w.polkitd(func(a string) (bool, bool, error) {
		return a != "org.freedesktop.login1.inhibit-handle-lid-switch", false, nil
	})
	if _, err := w.m.Inhibit(desk, dbus.Message{}, "sleep:idle:sleep", "w", "y", "block"); err != nil {
		t.Errorf("sleep:idle block: %v", err)
	}
	if want := []string{"org.freedesktop.login1.inhibit-block-sleep", "org.freedesktop.login1.inhibit-block-idle"}; fmt.Sprint(f.asked) != fmt.Sprint(want) {
		t.Errorf("asked %v, want %v", f.asked, want)
	}
	if _, err := w.m.Inhibit(desk, dbus.Message{}, "handle-power-key:handle-lid-switch", "w", "y", "block"); !denied(err) {
		t.Errorf("one class refused by polkit: %v, want AccessDenied", err)
	}
	f.asked = nil
	for _, args := range [][2]string{{"sleep:bogus", "block"}, {"sleep", "forever"}, {"idle", "delay"}} {
		if _, err := w.m.Inhibit(desk, dbus.Message{}, args[0], "w", "y", args[1]); err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
			t.Errorf("%v: %v, want InvalidArgs", args, err)
		}
	}
	if len(f.asked) != 0 {
		t.Errorf("polkitd asked %v about invalid arguments", f.asked)
	}
}

// The built-in defaults are the ones the shipped policy declares.
func TestInhibitDefaultsMatchPolicy(t *testing.T) {
	b, err := os.ReadFile("../../data/polkit-1/actions/org.freedesktop.login1.slinit-logind.policy")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Actions []struct {
			ID       string `xml:"id,attr"`
			Any      string `xml:"defaults>allow_any"`
			Inactive string `xml:"defaults>allow_inactive"`
			Active   string `xml:"defaults>allow_active"`
		} `xml:"action"`
	}
	if err := xml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, a := range cfg.Actions {
		anyMay, ok := inhibitActions[a.ID]
		if !ok {
			continue
		}
		seen++
		if anyMay != (a.Any == "yes") || a.Inactive != "yes" || a.Active != "yes" {
			t.Errorf("%s: policy %s/%s/%s, built-in anyone=%v", a.ID, a.Any, a.Inactive, a.Active, anyMay)
		}
	}
	if seen != len(inhibitActions) {
		t.Errorf("policy declares %d of the %d inhibit actions", seen, len(inhibitActions))
	}
}

// SetWallMessage checks the text as systemd does, and a call that changes
// nothing succeeds without a question; the property is checked too.
func TestSetWallMessageRules(t *testing.T) {
	w := newPowerWorld(t, 2)
	user := w.caller(":1.user", 1000, 4242, "")
	rootc := w.caller(":1.root", 0, 1, "")
	f := w.polkitd(func(string) (bool, bool, error) { return false, false, nil })
	for _, bad := range []string{"line\x1b[2J", "bell\a", "del\x7f"} {
		if err := w.m.SetWallMessage(rootc, dbus.Message{}, bad, true); err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
			t.Errorf("%q: %v, want InvalidArgs", bad, err)
		}
		if err := (&managerProperties{m: w.m}).Set(rootc, iface, "WallMessage", dbus.MakeVariant(bad)); err == nil {
			t.Errorf("property set to %q", bad)
		}
	}
	if err := w.m.SetWallMessage(rootc, dbus.Message{}, "down at 12:00\n\tback at 13:00", true); err != nil {
		t.Errorf("newline and tab: %v", err)
	}
	if err := w.m.SetWallMessage(user, dbus.Message{}, "down at 12:00\n\tback at 13:00", true); err != nil {
		t.Errorf("unchanged, from a user: %v", err)
	}
	if len(f.asked) != 0 {
		t.Errorf("polkitd asked %v for a call that changes nothing", f.asked)
	}
	if err := w.m.SetWallMessage(user, dbus.Message{}, "mine now", true); !denied(err) {
		t.Errorf("a change refused by polkit: %v", err)
	}
}

// A lock that names no class is refused as systemd refuses it
// (inhibit_what_from_string <= 0: InvalidArgs), whoever asks; it was
// granted to anyone, as there was no class to ask polkitd about.
func TestInhibitWithoutClassRefused(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "r1", UserID: 1002, Remote: true})
	callers := []dbus.Sender{
		w.caller(":1.ssh", 1002, 4444, "r1"),
		w.caller(":1.daemon", 1003, 4545, ""),
		w.caller(":1.root", 0, 1, ""),
	}
	f := w.polkitd(func(string) (bool, bool, error) { return true, false, nil })
	for _, c := range callers {
		for _, what := range []string{"", ":", "::"} {
			for _, mode := range []string{"block", "delay"} {
				// A granted lock's descriptor is replyFD's to close.
				_, err := w.m.Inhibit(c, dbus.Message{}, what, "w", "y", mode)
				if err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
					t.Errorf("%s: Inhibit(%q, %s) = %v, want InvalidArgs", c, what, mode, err)
				}
			}
		}
	}
	if len(f.asked) != 0 {
		t.Errorf("polkitd asked %v", f.asked)
	}
}

// A delay lock is not taken while shutdown or sleep is under way, and
// polkitd may take up to 25 s to answer: the check is made again once it
// has, as systemd re-runs method_inhibit from the top on polkit's reply.
func TestInhibitDelayRecheckedAfterPolkit(t *testing.T) {
	for _, state := range []string{"shutdown", "sleep"} {
		w := newPowerWorld(t, 2)
		w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, TTY: "tty2"})
		desk := w.caller(":1.desk", 1000, 4242, "c2")
		asking, answer := make(chan struct{}), make(chan struct{})
		w.polkitd(func(string) (bool, bool, error) {
			close(asking)
			<-answer
			return true, false, nil
		})
		done := make(chan *dbus.Error)
		go func() {
			_, err := w.m.Inhibit(desk, dbus.Message{}, state, "w", "y", "delay")
			done <- err
		}()
		<-asking
		w.m.mu.Lock()
		if state == "shutdown" {
			w.m.preparingForShutdown = true
		} else {
			w.m.sleeping = true
		}
		w.m.mu.Unlock()
		close(answer)
		if err := <-done; err == nil || err.Name != "org.freedesktop.login1.OperationInProgress" {
			t.Errorf("%s began while polkitd was asked: %v, want OperationInProgress", state, err)
		}
	}
}
