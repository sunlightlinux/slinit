package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

var (
	root                *agent
	alice, bob, carol   *agent
	sAlice, sBob, sCaro string // session ids
)

const (
	sIf = login1 + ".Session"
	uIf = login1 + ".User"
	eIf = login1 + ".Seat"

	seat0 = lPath + "/seat/seat0"
)

func sp(id string) string { return lPath + "/session/" + id } // ours start with "c"
func up(uid int) string   { return fmt.Sprintf("%s/user/_%d", lPath, uid) }

// create makes a session as pam_slinit does.
func create(uid, pid int, typ, class, seat string, vt int, tty string, remote bool) answer {
	return root.m("CreateSession", fmt.Sprint("u ", uid), fmt.Sprint("u ", pid), "s login", "s "+typ,
		"s "+class, "s ", "s "+seat, fmt.Sprint("u ", vt), "s "+tty, "s ", fmt.Sprint("b ", remote), "s ", "s ", "a(sv) ")
}

// session is create for an agent that becomes the leader.
func session(a *agent, typ, class, seat string, vt int, tty string, remote bool) string {
	r := create(a.uid, a.pid(), typ, class, seat, vt, tty, remote)
	if r.Err != "" {
		fatal("CreateSession for %s: %v", a.name, r)
	}
	return r.Body[0]
}

// login makes three users at work: alice in front on tty1, bob in the
// background on tty2, carol from another machine.
func login() {
	root = newAgent("root", 0)
	ck(eventually(func() bool { return root.m("ListSessions").String() == "ok []" }), "nobody is logged in", root.m("ListSessions"))
	alice, bob, carol = newAgent("alice", 1000), newAgent("bob", 1001), newAgent("carol", 1002)
	sAlice = session(alice, "wayland", "user", "seat0", 1, "tty1", false)
	sBob = session(bob, "tty", "user", "seat0", 2, "tty2", false)
	sCaro = session(carol, "tty", "user", "", 0, "pts/7", true)
	ck(eventually(func() bool { return sess(sAlice, "Active") == "true" }), "alice is in front", sess(sAlice, "State"))
}

func denied(r answer) bool { return r.Err == accessNo || r.Err == authReq }

func sess(id, prop string) string   { return root.get(login1, sp(id), sIf, prop) }
func user(uid int, p string) string { return root.get(login1, up(uid), uIf, p) }

func sh(format string, a ...any) string {
	out, err := exec.Command("sh", "-c", fmt.Sprintf(format, a...)).CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil {
		s += " [" + err.Error() + "]"
	}
	return s
}

func put(p, s string) {
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		fatal("%v", err)
	}
}

func scLogin() {
	mark := signals.mark()
	login()
	wantSig(mark, "SessionNew", "/login1", sAlice, "SessionNew")
	wantSig(mark, "UserNew", "/login1", "1000", "UserNew")
	eq(alice.m("GetSession", "s auto").String(), "ok "+sp(sAlice), "GetSession(auto)")
	eq(sess(sBob, "Active"), "false", "bob is in the background")
	r := create(1000, alice.pid(), "tty", "user", "", 0, "", false)
	ck(r.Err == login1+".SessionBusy", "a process has one session", r)
	var st syscall.Stat_t
	ck(syscall.Stat("/run/user/1000", &st) == nil && st.Uid == 1000 && st.Mode&0o777 == 0o700, "alice's runtime directory", st.Uid, st.Mode)

	// The monotonic time of an idle terminal is the same at each look, and
	// nothing is announced when nothing changed.
	ck(eventually(func() bool { return sess(sBob, "IdleHint") == "true" }), "bob's terminal is idle")
	idle := sess(sBob, "IdleSinceHintMonotonic")
	for range 5 {
		if got := sess(sBob, "IdleSinceHintMonotonic"); got != idle {
			ck(false, "IdleSinceHintMonotonic is steady", idle, " then ", got)
		}
	}

	// The terminal switches.
	mark = signals.mark()
	r = alice.call(login1, sp(sBob), sIf+".Activate")
	ck(r.Err == "", "alice switches to bob", r)
	wantSig(mark, "PropertiesChanged", "/seat/seat0", sBob, "the seat's ActiveSession announced")
	wantSig(mark, "PropertiesChanged", sp(sAlice), "Active:false", "alice's Active announced")
	r = bob.call(login1, seat0, eIf+".SwitchTo", "u 1")
	ck(r.Err == "", "bob switches back", r)
	ck(eventually(func() bool { return sess(sAlice, "Active") == "true" }), "alice is in front again")

	// Locking.
	mark = signals.mark()
	r = alice.m("LockSession", "s "+sAlice)
	ck(r.Err == "", "alice locks her session", r)
	wantSig(mark, "Lock", sp(sAlice), "", "the Lock signal")
	r = alice.call(login1, sp(sAlice), sIf+".SetLockedHint", "b true")
	ck(r.Err == "", "SetLockedHint", r)
	wantSig(mark, "PropertiesChanged", sp(sAlice), "LockedHint:true", "LockedHint announced")

	// A second session, and the daemon gone and back.
	came := user(1000, "Timestamp") + " " + user(1000, "TimestampMonotonic")
	two := newAgent("alice", 1000)
	second := session(two, "tty", "user", "", 0, "", false)
	lock := alice.m("Inhibit", "s sleep", "s ", "s ", "s block")
	ck(lock.FDs == 1, "a lock without a name", lock)
	old := sh("pidof slinit-logind")
	sh("kill -9 %s", old)
	ck(eventually(func() bool {
		p := sh("pidof slinit-logind")
		return p != old && !strings.Contains(p, "exit") && root.mget("BlockInhibited") == "sleep"
	}), "slinit-logind is back and has the lock", root.mget("BlockInhibited"))
	eq(user(1000, "Timestamp")+" "+user(1000, "TimestampMonotonic"), came, "alice came when she came")
	eq(sess(sAlice, "LockedHint")+" "+sess(sAlice, "State"), "true active", "her session is as it was")
	alice.do(request{Op: "close"})
	ck(eventually(func() bool { return root.mget("BlockInhibited") == "" }), "the lock ends with its descriptor")

	// The ends.
	mark = signals.mark()
	two.kill()
	wantSig(mark, "SessionRemoved", "/login1", second, "a session ends with its leader")
	r = root.m("ReleaseSession", "s "+sCaro)
	ck(r.Err == "", "ReleaseSession", r)
	wantSig(mark, "SessionRemoved", "/login1", sCaro, "carol's session ends")
	wantSig(mark, "UserRemoved", "/login1", "1002", "carol goes UserStopDelaySec later")
	ck(len(root.m("ListUsers").Body) == 1 && user(1000, "State") == "active", "alice stays", root.m("ListUsers"))
}

func scInhibit() {
	login()
	mark := signals.mark()
	r := alice.m("Inhibit", "s shutdown:sleep", "s editor", "s unsaved", "s block")
	ck(r.FDs == 1, "alice takes a block lock", r)
	wantSig(mark, "PropertiesChanged", "/login1", "BlockInhibited", "BlockInhibited announced")
	for _, m := range []string{"PowerOff", "Reboot", "Suspend"} {
		r = root.m(m, "b false")
		ck(r.Err == login1+".BlockedByInhibitorLock", m+" is refused under a block lock", r)
	}
	r = carol.m("Inhibit", "s shutdown", "s x", "s y", "s block")
	ck(denied(r), "carol, far away, takes no block lock", r)
	r = carol.m("Inhibit", "s shutdown", "s x", "s y", "s delay")
	ck(r.FDs == 1, "carol takes a delay lock", r)
	carol.kill()
	ck(eventually(func() bool { return root.mget("DelayInhibited") == "" }), "a lock goes with its holder", root.m("ListInhibitors"))
	alice.do(request{Op: "close"})
	ck(eventually(func() bool { return root.mget("BlockInhibited") == "" }), "no lock is left", root.m("ListInhibitors"))

	// A shutdown that is scheduled, and withdrawn.
	at := time.Now().Add(time.Hour + 300*time.Millisecond).UnixMicro()
	mark = signals.mark()
	r = alice.m("ScheduleShutdown", "s reboot", fmt.Sprint("t ", at))
	ck(r.Err == "", "alice schedules a reboot", r)
	eq(root.mget("ScheduledShutdown"), fmt.Sprintf("[reboot %d]", at), "ScheduledShutdown is the time asked for")
	r = bob.m("ScheduleShutdown", "s poweroff", fmt.Sprint("t ", at))
	ck(denied(r), "bob, in the background, schedules none", r)
	eq(alice.m("CancelScheduledShutdown").String(), "ok true", "alice cancels it")
	eq(root.mget("ScheduledShutdown"), "[ 0]", "nothing is scheduled")
}

// stateChanging are the calls that change something, as a user who has
// nothing to do with it makes them. %s is alice's session.
var stateChanging = [][]string{
	{login1, lPath, mgr + "CreateSession", "u 1002", "u 0", "s login", "s tty", "s user", "s ", "s ", "u 0", "s ", "s ", "b false", "s ", "s ", "a(sv) "},
	{login1, lPath, mgr + "ReleaseSession", "s %s"},
	{login1, lPath, mgr + "ActivateSession", "s %s"},
	{login1, lPath, mgr + "LockSession", "s %s"},
	{login1, lPath, mgr + "UnlockSession", "s %s"},
	{login1, lPath, mgr + "LockSessions"},
	{login1, lPath, mgr + "UnlockSessions"},
	{login1, lPath, mgr + "KillSession", "s %s", "s all", "i 9"},
	{login1, lPath, mgr + "KillUser", "u 1000", "i 9"},
	{login1, lPath, mgr + "TerminateSession", "s %s"},
	{login1, lPath, mgr + "TerminateUser", "u 1000"},
	{login1, lPath, mgr + "TerminateSeat", "s seat0"},
	{login1, lPath, mgr + "SetUserLinger", "u 1000", "b true", "b false"},
	{login1, lPath, mgr + "PowerOff", "b false"},
	{login1, lPath, mgr + "Reboot", "b false"},
	{login1, lPath, mgr + "Halt", "b false"},
	{login1, lPath, mgr + "Suspend", "b false"},
	{login1, lPath, mgr + "ScheduleShutdown", "s poweroff", "t 99999999999999"},
	{login1, lPath, mgr + "SetWallMessage", "s boo", "b true"},
	{login1, "session", sIf + ".Activate"},
	{login1, "session", sIf + ".Lock"},
	{login1, "session", sIf + ".Unlock"},
	{login1, "session", sIf + ".Terminate"},
	{login1, "session", sIf + ".Kill", "s all", "i 9"},
	{login1, "session", sIf + ".SetIdleHint", "b true"},
	{login1, "session", sIf + ".SetLockedHint", "b true"},
	{login1, "session", sIf + ".TakeControl", "b true"},
	{login1, up(1000), uIf + ".Terminate"},
	{login1, up(1000), uIf + ".Kill", "i 9"},
	{login1, seat0, eIf + ".Terminate"},
	{login1, seat0, eIf + ".SwitchTo", "u 2"},
	{host1, hPath, host1 + ".SetHostname", "s evil", "b false"},
	{host1, hPath, host1 + ".SetStaticHostname", "s evil", "b false"},
	{host1, hPath, host1 + ".SetPrettyHostname", "s evil", "b false"},
	{host1, hPath, host1 + ".SetIconName", "s evil", "b false"},
	{host1, hPath, host1 + ".SetChassis", "s vm", "b false"},
	{host1, hPath, host1 + ".SetDeployment", "s evil", "b false"},
	{host1, hPath, host1 + ".SetLocation", "s evil", "b false"},
	{host1, hPath, host1 + ".SetTags", "as ['evil']"},
	{host1, hPath, host1 + ".GetProductUUID", "b false"},
	{time1, tPath, time1 + ".SetTime", "x 1000000", "b true", "b false"},
	{time1, tPath, time1 + ".SetTimezone", "s Europe/Paris", "b false"},
	{time1, tPath, time1 + ".SetLocalRTC", "b true", "b false", "b false"},
	{time1, tPath, time1 + ".SetNTP", "b false", "b false"},
	{locale1, locPath, locale1 + ".SetLocale", "as ['LANG=C.UTF-8']", "b false"},
	{locale1, locPath, locale1 + ".SetX11Keyboard", "s de", "s ", "s ", "s ", "b false", "b false"},
}

func refuseAll(when string) {
	settings := func() string {
		return sh("hostname; for f in hostname machine-info locale.conf timezone adjtime vconsole.conf; do echo $f; cat /etc/$f 2>/dev/null; done; readlink /etc/localtime")
	}
	before := settings()
	for _, c := range stateChanging {
		path := c[1]
		if path == "session" {
			path = sp(sAlice)
		}
		var args []string
		for _, a := range c[3:] {
			args = append(args, strings.ReplaceAll(a, "%s", sAlice))
		}
		r := carol.call(c[0], path, c[2], args...)
		if !denied(r) {
			ck(false, c[2]+" by another user "+when, r)
		}
	}
	ck(true, fmt.Sprintf("%d calls by another user looked at, %s", len(stateChanging), when))
	eq(sess(sAlice, "State")+" "+sess(sAlice, "LockedHint")+" "+user(1000, "Linger"), "active false false", "alice's session is untouched")
	eq(settings(), before, "no setting was changed")
}

// scAccess: who may do what with polkitd's defaults, with a rule that says
// no or yes, and without polkitd.
func scAccess() {
	login()
	put("/etc/slinit.d/chronyd", "type = process\ncommand = /bin/sleep 100000\n")
	refuseAll("with the defaults")
	eq(alice.m("CanPowerOff").String()+", "+bob.m("CanPowerOff").String(), "ok yes, ok challenge", "CanPowerOff in front and in the background")

	rule := "/etc/polkit-1/rules.d/10-test.rules"
	put(rule, `polkit.addRule(function(action, subject) {
  if (action.id.indexOf("org.freedesktop.") != 0) return;
  if (subject.user == "alice") return polkit.Result.NO;
  if (subject.user == "carol") return polkit.Result.YES;
});
`)
	ck(eventually(func() bool { return alice.m("CanPowerOff").String() == "ok no" }), "a rule that says no", alice.m("CanPowerOff"))
	r := alice.call(host1, hPath, host1+".SetLocation", "s here", "b false")
	ck(r.Err == accessNo, "alice may not set the location", r)
	r = alice.m("Inhibit", "s shutdown", "s x", "s y", "s block")
	ck(r.Err == accessNo, "alice may not hold up a shutdown", r)
	r = carol.call(host1, hPath, host1+".SetLocation", "s there", "b false")
	ck(r.Err == "", "carol may, by the rule", r)
	r = carol.m("LockSession", "s "+sAlice)
	ck(r.Err == "", "and lock alice's session", r)
	os.Remove(rule)
	os.Remove("/etc/machine-info")
	ck(eventually(func() bool { return denied(carol.m("LockSession", "s "+sAlice)) }), "the rule is gone")

	sh("rm /usr/share/dbus-1/system-services/org.freedesktop.PolicyKit1.service")
	sh("dbus-send --system --print-reply --dest=org.freedesktop.DBus / org.freedesktop.DBus.ReloadConfig")
	sh("slinitctl --system stop polkitd")
	refuseAll("without polkitd")
	r = root.call(host1, hPath, host1+".SetLocation", "s here", "b false")
	ck(r.Err == "", "root needs no polkitd", r)
}
