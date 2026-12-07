package main

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
)

// powerAuthzCase is one row of the power-off authorization matrix, run
// through D-Bus (PowerOffWithFlags) and through Varlink
// (io.systemd.Shutdown.PowerOff) by the same table.
type powerAuthzCase struct {
	name string
	uid  uint32 // the caller
	// session puts the caller in the active local session.
	session bool
	lock    string // "", "block" or "block-weak", held by uid 1000
	skip    bool   // SD_LOGIND_SKIP_INHIBITORS / skipInhibitors
	polkit  string // "" for no polkitd, "yes", "no", "fail"
	// dbus is what D-Bus answers: "ok", "blocked" or "denied".
	dbus string
}

var powerAuthzCases = []powerAuthzCase{
	{name: "root", uid: 0, dbus: "ok"},
	{name: "root over a block lock", uid: 0, lock: "block", dbus: "blocked"},
	{name: "root skipping a block lock", uid: 0, lock: "block", skip: true, dbus: "ok"},
	{name: "root over a weak lock", uid: 0, lock: "block-weak", dbus: "ok"},
	{name: "root, polkitd says no", uid: 0, polkit: "no", dbus: "ok"},
	{name: "root, polkitd failing", uid: 0, polkit: "fail", dbus: "ok"},
	{name: "active local user", uid: 1000, session: true, dbus: "ok"},
	{name: "active local user, polkitd says no", uid: 1000, session: true, polkit: "no", dbus: "denied"},
	{name: "active local user, polkitd failing", uid: 1000, session: true, polkit: "fail", dbus: "denied"},
	{name: "user without a session", uid: 1000, dbus: "denied"},
	{name: "user without a session, polkitd says yes", uid: 1000, polkit: "yes", dbus: "ok"},
	{name: "active local user over a block lock", uid: 1000, session: true, lock: "block", dbus: "blocked"},
}

// varlinkWant is what Varlink answers for a row: what D-Bus answers for
// root; PermissionDenied for anyone else, whom polkitd cannot be asked
// about over Varlink (pkg/polkit has no unix-process subject).
func (c powerAuthzCase) varlinkWant() string {
	if c.uid != 0 {
		return "denied"
	}
	return c.dbus
}

// world builds the row: sessions, the lock, polkitd and a fake
// slinit-shutdown, whose argv log it returns.
func (c powerAuthzCase) world(t *testing.T) (*powerWorld, string) {
	t.Helper()
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, TTY: "tty2"})
	if c.lock != "" {
		f, _, err := w.m.inhibitors.add("shutdown", "backup", "copying", c.lock, 1000, 1)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
	}
	switch c.polkit {
	case "yes", "no":
		ok := c.polkit == "yes"
		w.polkitd(func(string) (bool, bool, error) { return ok, false, nil })
	case "fail":
		w.polkitd(func(string) (bool, bool, error) {
			return false, false, dbus.NewError("org.freedesktop.DBus.Error.NoReply", nil)
		})
	}
	return w, stubShutdown(t, 0)
}

func (c powerAuthzCase) callerSession() string {
	if c.session {
		return "c2"
	}
	return ""
}

func dbusOutcome(err *dbus.Error) string {
	switch {
	case err == nil:
		return "ok"
	case blockedByLock(err):
		return "blocked"
	case denied(err):
		return "denied"
	}
	return "other: " + err.Name
}

func varlinkOutcome(name string) string {
	switch name {
	case "":
		return "ok"
	case "io.systemd.Shutdown.BlockedByInhibitor":
		return "blocked"
	case vlErrPermissionDenied:
		return "denied"
	}
	return "other: " + name
}

// The same rows through D-Bus, so the table is known to say what the
// D-Bus path does.
func TestPowerAuthzMatrixDBus(t *testing.T) {
	for _, c := range powerAuthzCases {
		t.Run(c.name, func(t *testing.T) {
			w, log := c.world(t)
			a := w.caller(":1.x", c.uid, 4242, c.callerSession())
			var flags uint64
			if c.skip {
				flags |= sdLogindSkipInhibitors
			}
			if got := dbusOutcome(w.m.PowerOffWithFlags(a, dbus.Message{}, flags)); got != c.dbus {
				t.Fatalf("D-Bus: %s, want %s", got, c.dbus)
			}
			if c.dbus == "ok" {
				waitUntil(t, 5*time.Second, "slinit-shutdown", func() bool { return readArgs(log) != "" })
			}
		})
	}
}

// io.systemd.Shutdown.PowerOff decides with the D-Bus path's function,
// for root; and refuses the rest.
func TestPowerAuthzMatrixVarlink(t *testing.T) {
	for _, c := range powerAuthzCases {
		t.Run(c.name, func(t *testing.T) {
			w, log := c.world(t)
			orig := varlinkPeerPrivileged
			varlinkPeerPrivileged = func(*varlinkPeer) bool { return c.uid == 0 }
			t.Cleanup(func() { varlinkPeerPrivileged = orig })
			// The peer is this process; the world says who it is.
			self := varlinkSender(&varlinkPeer{uid: uint32(os.Getuid()), pid: int32(os.Getpid())})
			w.caller(self, c.uid, uint32(os.Getpid()), c.callerSession())
			v := vlDial(t, vlServe(t, w.m))
			params := map[string]any{}
			if c.skip {
				params["skipInhibitors"] = true
			}
			p, e := v.call("io.systemd.Shutdown.PowerOff", params)
			want := c.varlinkWant()
			if got := varlinkOutcome(e); got != want {
				t.Fatalf("Varlink: %s %v, want %s", got, p, want)
			}
			if want == "blocked" && (p["who"] != "backup" || p["why"] != "copying") {
				t.Errorf("BlockedByInhibitor names %v, want backup/copying", p)
			}
			if want == "ok" {
				waitUntil(t, 5*time.Second, "slinit-shutdown", func() bool { return readArgs(log) != "" })
				if got := strings.TrimSpace(readArgs(log)); got != "-p" {
					t.Errorf("slinit-shutdown got %q, want -p", got)
				}
			} else if readArgs(log) != "" {
				t.Errorf("refused, yet slinit-shutdown ran: %q", readArgs(log))
			}
		})
	}
}

// vlRootPower serves a power world whose Varlink peer, this process,
// is root; it returns the socket and the fake slinit-shutdown's log.
func vlRootPower(t *testing.T) (string, string) {
	t.Helper()
	w := newPowerWorld(t, 2)
	orig := varlinkPeerPrivileged
	varlinkPeerPrivileged = func(*varlinkPeer) bool { return true }
	t.Cleanup(func() { varlinkPeerPrivileged = orig })
	self := varlinkSender(&varlinkPeer{uid: uint32(os.Getuid()), pid: int32(os.Getpid())})
	w.caller(self, 0, uint32(os.Getpid()), "")
	log := stubShutdown(t, 0)
	return vlServe(t, w.m), log
}

// Each method reaches slinit-shutdown with its own flag, and a second
// request while one is under way is AlreadyInProgress.
func TestVarlinkShutdownMethods(t *testing.T) {
	for method, flag := range map[string]string{"PowerOff": "-p", "Reboot": "-r", "Halt": "-h", "KExec": "-k", "SoftReboot": "-s"} {
		t.Run(method, func(t *testing.T) {
			path, log := vlRootPower(t)
			v := vlDial(t, path)
			if _, e := v.call("io.systemd.Shutdown."+method, map[string]any{"allowInteractiveAuthentication": false}); e != "" {
				t.Fatalf("%s: %s", method, e)
			}
			waitUntil(t, 5*time.Second, "slinit-shutdown", func() bool { return readArgs(log) != "" })
			if got := strings.TrimSpace(readArgs(log)); got != flag {
				t.Errorf("slinit-shutdown got %q, want %q", got, flag)
			}
			if _, e := v.call("io.systemd.Shutdown."+method, nil); e != "io.systemd.Shutdown.AlreadyInProgress" {
				t.Errorf("second %s: %q, want AlreadyInProgress", method, e)
			}
		})
	}
}

// Parameters are checked: unknown ones and the wrong types are named.
func TestVarlinkShutdownParameters(t *testing.T) {
	path, log := vlRootPower(t)
	v := vlDial(t, path)
	for _, params := range []map[string]any{
		{"force": true},
		{"skipInhibitors": "yes"},
		{"allowInteractiveAuthentication": 1},
	} {
		p, e := v.call("io.systemd.Shutdown.PowerOff", params)
		if e != vlErrInvalidParameter {
			t.Errorf("%v: %q %v, want InvalidParameter", params, e, p)
		}
	}
	if readArgs(log) != "" {
		t.Error("a refused call reached slinit-shutdown")
	}
}

// A pseudo sender that names a Varlink peer who is not root never
// reaches polkitd, which would answer for a bus name nobody owns, and
// whose absence would hand the decision to the built-in rule.
func TestVarlinkSenderNeverAsksPolkit(t *testing.T) {
	w := newPowerWorld(t, 2)
	w.session(SessionRecord{ID: "c2", UserID: 1000, SeatID: "seat0", VTNr: 2, TTY: "tty2"})
	s := w.caller(varlinkSender(&varlinkPeer{uid: 1000, pid: 4242}), 1000, 4242, "c2")
	f := w.polkitd(func(string) (bool, bool, error) { return true, false, nil })
	if err := w.m.authorizePower(s, "poweroff", false, false); !denied(err) {
		t.Errorf("a Varlink peer that is not root: %v, want AccessDenied", err)
	}
	if len(f.asked) != 0 {
		t.Errorf("polkitd asked about a Varlink peer: %v", f.asked)
	}
}

// The real resolver reads the uid and pid back from the pseudo sender,
// without a bus.
func TestVarlinkSenderResolves(t *testing.T) {
	s := varlinkSender(&varlinkPeer{uid: 0, pid: 77})
	m := &manager{}
	if uid, err := m.callerUIDOf(s); err != nil || uid != 0 {
		t.Errorf("uid %d %v", uid, err)
	}
	if pid, err := m.callerPIDOf(s); err != nil || pid != 77 {
		t.Errorf("pid %d %v", pid, err)
	}
	if _, err := m.callerUIDOf(":1.5"); err == nil {
		t.Error("a bus name resolved without a bus")
	}
}

// io.systemd.service: Ping answers; GetEnvironment is root's; the log
// level and Reload are not implemented.
func TestVarlinkServiceInterface(t *testing.T) {
	m, path := vlRootManager(t)
	_ = m
	v := vlDial(t, path)
	if _, e := v.call("io.systemd.service.Ping", nil); e != "" {
		t.Errorf("Ping: %s", e)
	}
	if _, e := v.call("io.systemd.service.Ping", map[string]any{"x": 1}); e != vlErrInvalidParameter {
		t.Errorf("Ping with a parameter: %q", e)
	}
	t.Setenv("SLINIT_VL_TEST", "1")
	p, e := v.call("io.systemd.service.GetEnvironment", nil)
	env, _ := p["environment"].([]any)
	found := false
	for _, x := range env {
		if x == "SLINIT_VL_TEST=1" {
			found = true
		}
	}
	if e != "" || !found {
		t.Errorf("GetEnvironment: %q, %d entries, ours found %v", e, len(env), found)
	}
	for _, meth := range []string{"SetLogLevel", "GetLogLevel", "Reload"} {
		if _, e := v.call("io.systemd.service."+meth, nil); e != vlErrMethodNotImplemented {
			t.Errorf("%s: %q, want MethodNotImplemented", meth, e)
		}
	}
	orig := varlinkPeerPrivileged
	varlinkPeerPrivileged = func(*varlinkPeer) bool { return false }
	t.Cleanup(func() { varlinkPeerPrivileged = orig })
	if _, e := v.call("io.systemd.service.GetEnvironment", nil); e != vlErrPermissionDenied {
		t.Errorf("GetEnvironment from a user: %q, want PermissionDenied", e)
	}
	if _, e := v.call("io.systemd.service.Ping", nil); e != "" {
		t.Errorf("Ping from a user: %s", e)
	}
}

// The interfaces are listed and described.
func TestVarlinkShutdownIntrospection(t *testing.T) {
	v := vlDial(t, vlServe(t, &manager{}))
	p, _ := v.call("org.varlink.service.GetInfo", nil)
	ifaces, _ := p["interfaces"].([]any)
	have := map[any]bool{}
	for _, i := range ifaces {
		have[i] = true
	}
	for _, name := range []string{"io.systemd.Shutdown", "io.systemd.service"} {
		if !have[name] {
			t.Errorf("GetInfo does not list %s: %v", name, ifaces)
		}
		d, e := v.call("org.varlink.service.GetInterfaceDescription", map[string]any{"interface": name})
		if e != "" || !strings.Contains(d["description"].(string), "interface "+name) {
			t.Errorf("%s: %q %v", name, e, d)
		}
	}
}

// The handler refuses a peer that is not root itself, before the
// decision function is reached: nothing asks who the caller is, and no
// lock or polkit rule is consulted. (authorizePowerWith refuses such a
// peer too; this pins the first gate, not the second.)
func TestVarlinkShutdownGateBeforeDecision(t *testing.T) {
	w := newPowerWorld(t, 2)
	log := stubShutdown(t, 0)
	orig := varlinkPeerPrivileged
	varlinkPeerPrivileged = func(*varlinkPeer) bool { return false }
	t.Cleanup(func() { varlinkPeerPrivileged = orig })
	var asked []dbus.Sender
	ou, op := senderUID, senderPID
	senderUID = func(_ *manager, s dbus.Sender) (uint32, error) { asked = append(asked, s); return 0, nil }
	senderPID = func(_ *manager, s dbus.Sender) (uint32, error) { asked = append(asked, s); return 1, nil }
	t.Cleanup(func() { senderUID, senderPID = ou, op })
	f := w.polkitd(func(string) (bool, bool, error) { return true, false, nil })
	v := vlDial(t, vlServe(t, w.m))
	for _, meth := range []string{"PowerOff", "Reboot", "Halt", "KExec", "SoftReboot"} {
		if _, e := v.call("io.systemd.Shutdown."+meth, map[string]any{"skipInhibitors": true}); e != vlErrPermissionDenied {
			t.Errorf("%s from a peer that is not root: %q", meth, e)
		}
	}
	if len(asked) != 0 || len(f.asked) != 0 || readArgs(log) != "" {
		t.Errorf("reached the decision: senders %v, polkit %v, shutdown %q", asked, f.asked, readArgs(log))
	}
}
