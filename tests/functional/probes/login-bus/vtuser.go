package main

import (
	"fmt"
	"strings"
	"syscall"
)

// state is the state slinitctl gives for a service.
func state(svc string) string {
	for _, l := range strings.Split(sh("slinitctl --system status %s", svc), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(l), "State:"); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func started(svc string) bool { return strings.HasPrefix(state(svc), "STARTED") }

// scVTUser: terminals that get a login prompt, a terminal that is taken
// over from a dead session, and a lingering user who is terminated.
func scVTUser() {
	login()
	eq(root.mget("NAutoVTs"), "4", "NAutoVTs as configured")

	// tty3 is free, tty2 is bob's and tty5 past the number.
	for _, vt := range []int{2, 5, 3} {
		r := root.call(login1, seat0, eIf+".SwitchTo", fmt.Sprint("u ", vt))
		ck(r.Err == "", fmt.Sprintf("switch to tty%d", vt), r)
		ck(eventually(func() bool {
			return strings.TrimSpace(sh("cat /sys/class/tty/tty0/active")) == fmt.Sprintf("tty%d", vt)
		}), fmt.Sprintf("tty%d is in front", vt))
	}
	ck(eventually(func() bool { return started("autovt@tty3") }), "tty3 got its login prompt", state("autovt@tty3"))
	ck(!started("autovt@tty5"), "tty5 got none", state("autovt@tty5"))
	ck(!started("autovt@tty2"), "nor did tty2, where bob is", state("autovt@tty2"))
	root.call(login1, seat0, eIf+".SwitchTo", "u 1")

	// The daemon's answer to a login right behind a leader's death.
	for i := range 20 {
		_ = bob.cmd.Process.Signal(syscall.SIGKILL)
		_ = bob.cmd.Wait()
		// Started before, the next leader would not be much slower.
		bob = newAgent("bob", 1001)
		r := create(1001, bob.pid(), "tty", "user", "seat0", 2, "tty2", false)
		if r.Err != "" {
			ck(false, fmt.Sprintf("login %d on tty2 after its last leader died", i), r)
			break
		}
	}
	ck(len(root.m("ListSessions").Body) == 1, "ListSessions answers", root.m("ListSessions"))

	// A walk of the objects finds the sessions.
	r := root.call(login1, lPath, "org.freedesktop.DBus.Introspectable.Introspect")
	ck(r.Err == "" && strings.Contains(r.Body[0], `<node name="session"`), "the manager lists its children", r.Err)
	r = root.call(login1, lPath+"/session", "org.freedesktop.DBus.Introspectable.Introspect")
	ck(r.Err == "" && strings.Contains(r.Body[0], `"`+sAlice+`"`), "and they list the sessions", r)

	// Terminated, a lingering user has nothing left running.
	const um = "user-manager@1000"
	ck(eventually(func() bool { return started(um) }), "alice's service manager runs", state(um))
	r = root.m("SetUserLinger", "u 1000", "b true", "b false")
	ck(r.Err == "", "alice lingers", r)
	mark := signals.mark()
	r = root.m("TerminateUser", "u 1000")
	ck(r.Err == "", "TerminateUser", r)
	wantSig(mark, "SessionRemoved", "/login1", sAlice, "her session ends")
	wantSig(mark, "UserRemoved", "/login1", "1000", "she is gone")
	ck(eventually(func() bool { return !started(um) }), "her service manager is down", state(um))
	ck(strings.Contains(sh("ls /var/lib/systemd/linger"), "alice"), "she still lingers")
	r = root.m("SetUserLinger", "u 1000", "b true", "b false")
	ck(r.Err == "", "enable-linger again", r)
	ck(eventually(func() bool { return started(um) }), "starts it again", state(um))
}
