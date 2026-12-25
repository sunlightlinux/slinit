package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
	"github.com/sunlightlinux/slinit/pkg/polkit"
)

// The user/self, seat/self and seat/auto paths answer every method the
// objects they stand for do, with the same arguments.
func TestUserSeatAliasesCarryEveryMethod(t *testing.T) {
	for _, c := range []struct{ alias, real any }{
		{&userAlias{}, &userObject{}},
		{&seatAlias{}, &seatObject{}},
	} {
		alias, real := reflect.TypeOf(c.alias), reflect.TypeOf(c.real)
		for i := 0; i < real.NumMethod(); i++ {
			name := real.Method(i).Name
			am, ok := alias.MethodByName(name)
			if !ok {
				t.Errorf("%v lacks %s", alias, name)
				continue
			}
			rm := real.Method(i).Type
			same := am.Type.NumIn() == rm.NumIn() && am.Type.NumOut() == rm.NumOut()
			for j := 1; same && j < rm.NumIn(); j++ {
				same = am.Type.In(j) == rm.In(j)
			}
			for j := 0; same && j < rm.NumOut(); j++ {
				same = am.Type.Out(j) == rm.Out(j)
			}
			if !same {
				t.Errorf("%v.%s: %v, the object's %v", alias, name, am.Type, rm)
			}
		}
	}
}

// aliasWorld: alice (uid 1000) is in session c1 on seat0, bob's pid is
// in no session, and carol (1002) in seatless session c2.
func aliasWorld(t *testing.T) *manager {
	t.Helper()
	m := usersBus(t)
	if err := writeJSONAtomic(sessionFile("c2"), SessionRecord{ID: "c2", UserID: 1002}); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []uint32{1000, 1002} {
		if err := os.MkdirAll(filepath.Dir(userFile(uid)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeJSONAtomic(userFile(uid), UserRecord{UID: uid}); err != nil {
			t.Fatal(err)
		}
	}
	m.callerSessionFn = func(s dbus.Sender, name string) (SessionRecord, bool) {
		var rec SessionRecord
		switch s {
		case alice:
			return rec, readJSON(sessionFile("c1"), &rec)
		case ":1.carol":
			return rec, readJSON(sessionFile("c2"), &rec)
		}
		return rec, false
	}
	return m
}

func TestUserSelfResolvesTheCallersUser(t *testing.T) {
	m := aliasWorld(t)
	if uid, err := m.callerUser(alice); err != nil || uid != 1000 {
		t.Errorf("user/self for alice: %d, %v; want 1000", uid, err)
	}
	if _, err := m.callerUser(bob); err == nil || err.Name != "org.freedesktop.login1.NoUserForPID" {
		t.Errorf("user/self for a caller in no session: %v, want NoUserForPID", err)
	}
	// GetUser with UID_INVALID is the caller's user, as in systemd.
	if p, err := m.GetUser(alice, ^uint32(0)); err != nil || p != userPath(1000) {
		t.Errorf("GetUser(UID_INVALID) for alice: %v, %v", p, err)
	}
	if _, err := m.GetUser(bob, ^uint32(0)); err == nil || err.Name != "org.freedesktop.login1.NoUserForPID" {
		t.Errorf("GetUser(UID_INVALID) for bob: %v, want NoUserForPID", err)
	}
	// The alias acts for the caller's user and with the caller's rights.
	ua := &userAlias{m: m}
	if err := ua.Kill(alice, dbus.Message{}, 0); err == nil || err.Name != "org.freedesktop.DBus.Error.InvalidArgs" {
		t.Errorf("user/self Kill(0): %v, want InvalidArgs from the user's Kill", err)
	}
	if err := ua.Terminate(bob, dbus.Message{}); err == nil || err.Name != "org.freedesktop.login1.NoUserForPID" {
		t.Errorf("user/self Terminate for bob: %v, want NoUserForPID", err)
	}
}

func TestSeatSelfResolvesTheCallersSeat(t *testing.T) {
	m := aliasWorld(t)
	for _, name := range []string{"self", "auto"} {
		if id, err := m.callerSeat(alice, name); err != nil || id != "seat0" {
			t.Errorf("seat/%s for alice: %q, %v; want seat0", name, id, err)
		}
		if _, err := m.callerSeat(":1.carol", name); err == nil || err.Name != "org.freedesktop.login1.NoSuchSeat" {
			t.Errorf("seat/%s for a seatless session: %v, want NoSuchSeat", name, err)
		}
		if _, err := m.callerSeat(bob, name); err == nil || err.Name != "org.freedesktop.login1.NoSessionForPID" {
			t.Errorf("seat/%s for a caller in no session: %v, want NoSessionForPID", name, err)
		}
	}
	// A method on the alias is the seat's, with its checks: bob may not
	// switch VTs from outside any session, and is told so by the alias.
	sa := &seatAlias{m: m, name: "self"}
	if err := sa.SwitchTo(bob, dbus.Message{}, 2); err == nil || err.Name != "org.freedesktop.login1.NoSessionForPID" {
		t.Errorf("seat/self SwitchTo from a caller in no session: %v, want NoSessionForPID", err)
	}
	// alice resolves to seat0, but hers is not the seat's active local
	// session (nothing here says it is in front) and there is no polkit:
	// the seat's own check refuses her, so the alias did not skip it.
	if err := sa.SwitchTo(alice, dbus.Message{}, 2); err == nil || err.Name != "org.freedesktop.DBus.Error.AccessDenied" {
		t.Errorf("seat/self SwitchTo from a user not in front: %v, want AccessDenied from the seat's check", err)
	}
	// "auto" says so in systemd's words.
	_, err := m.callerSeat(bob, "auto")
	if err == nil || len(err.Body) != 1 ||
		err.Body[0] != "Caller does not belong to any known session and doesn't own any suitable session." {
		t.Errorf("seat/auto for a caller in no session: %v", err)
	}
}

// Over a bus: user/self is served, answers the caller's user's
// properties, and introspects as a User.
func TestUserSelfOverTheBus(t *testing.T) {
	aliasWorld(t)
	server, client := dbustest.Pair(t)
	m := &manager{conn: server, inhibitors: newInhibitRegistry()}
	m.callerSessionFn = func(dbus.Sender, string) (SessionRecord, bool) {
		var rec SessionRecord
		return rec, readJSON(sessionFile("c1"), &rec)
	}
	m.registerUserObject(UserRecord{UID: 1000, Name: "alice"})
	m.registerUserSeatAliases()

	obj := client.Object(busName, dbus.ObjectPath(objPath+"/user/self"))
	var all map[string]dbus.Variant
	if err := obj.Call("org.freedesktop.DBus.Properties.GetAll", 0, "").Store(&all); err != nil {
		t.Fatal(err)
	}
	if all["UID"].Value() != uint32(1000) || all["Name"].Value() != "alice" {
		t.Errorf("user/self: UID %v, Name %v", all["UID"], all["Name"])
	}
	if _, ok := all["IdleHint"]; !ok {
		t.Error("user/self has no IdleHint")
	}
	var xml string
	if err := obj.Call("org.freedesktop.DBus.Introspectable.Introspect", 0).Store(&xml); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`interface name="org.freedesktop.login1.User"`, `method name="Kill"`, `property name="Linger"`} {
		if !strings.Contains(xml, want) {
			t.Errorf("user/self introspection lacks %s", want)
		}
	}
	// seat/self: no seat object exported here, so the seat is unknown.
	err := client.Object(busName, dbus.ObjectPath(objPath+"/seat/self")).
		Call("org.freedesktop.DBus.Properties.Get", 0, seatIface, "Id").Err
	if e, ok := err.(dbus.Error); !ok || e.Name != "org.freedesktop.login1.NoSuchSeat" {
		t.Errorf("seat/self with no seat object: %v, want NoSuchSeat", err)
	}
}

// SetUserLinger with UID_INVALID is the caller's user, as in systemd:
// `loginctl enable-linger` with no argument sends it. It answered
// NoSuchUser, having asked polkit about someone else's linger. The
// action is still decided by the caller's own uid.
func TestSelfLingerByUIDInvalid(t *testing.T) {
	w := newPowerWorld(t, 2)
	prev := lingerDirs
	lingerDirs = []string{t.TempDir()}
	t.Cleanup(func() { lingerDirs = prev })
	passwd := t.TempDir() + "/passwd"
	if err := os.WriteFile(passwd, []byte("alice:x:1000:1000::/home/alice:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prevPW := passwdPath
	passwdPath = passwd
	t.Cleanup(func() { passwdPath = prevPW })
	t.Cleanup(func() { w.m.userMgrs.inflight.Wait() })
	alice := w.caller(":1.alice", 1000, 51, "")
	if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000, Name: "alice"}); err != nil {
		t.Fatal(err)
	}
	// bob (1001) runs a process inside alice's session, as su or sudo
	// would leave one: her user is the session's, not his.
	bob := w.caller(":1.bob", 1001, 52, "")
	w.m.callerSessionFn = func(s dbus.Sender, _ string) (SessionRecord, bool) {
		return SessionRecord{ID: "c9", UserID: 1000}, s == alice || s == bob
	}
	asked := ""
	w.m.polkit = &polkit.Checker{
		UID: func(s dbus.Sender) (uint32, error) { return w.uid[s], nil },
		Check: func(_ dbus.Sender, action string, _ map[string]string, _ bool) (bool, bool, error) {
			asked = action
			return action == setSelfLingerAction, false, nil
		},
	}
	// bob, from inside alice's session, lingers alice: that is someone
	// else's linger, and polkit is asked set-user-linger, which it denies.
	if err := w.m.SetUserLinger(bob, dbus.Message{}, ^uint32(0), true, true); !denied(err) || asked != setUserLingerAction {
		t.Errorf("bob in alice's session: %v (asked %q), want AccessDenied on set-user-linger", err, asked)
	}
	if userLingers("alice") {
		t.Fatal("bob lingered alice")
	}
	if err := w.m.SetUserLinger(alice, dbus.Message{}, ^uint32(0), true, true); err != nil || asked != setSelfLingerAction {
		t.Fatalf("enable-linger with no user: %v (asked %q)", err, asked)
	}
	if !userLingers("alice") {
		t.Error("alice does not linger")
	}
	if err := w.m.SetUserLinger(":1.nobody", dbus.Message{}, ^uint32(0), true, true); err == nil {
		t.Error("a caller in no session lingered someone")
	}
}

// A process in no session but of a user who is logged in elsewhere or
// lingers (a lingering user's service manager, which systemd finds by
// its cgroup) is that user's, by the uid the bus daemon vouches for, as
// GetUserByPID(0) falls back to the caller's uid. A user with no record
// is still nobody's.
func TestUserSelfFallsBackToTheCallersUID(t *testing.T) {
	m := aliasWorld(t)
	fakeBus(t, map[dbus.Sender]uint32{alice: 1000, bob: 1001, root: 0, ":1.mgr": 1002})
	if uid, err := m.callerUser(":1.mgr"); err != nil || uid != 1002 {
		t.Errorf("user/self for uid 1002's manager, in no session: %d, %v; want 1002", uid, err)
	}
	if _, err := m.callerUser(bob); err == nil || err.Name != "org.freedesktop.login1.NoUserForPID" {
		t.Errorf("user/self for bob, in no session and no user record: %v, want NoUserForPID", err)
	}
	if _, err := m.callerUser(ghost); err == nil {
		t.Error("user/self for a caller the bus does not know resolved")
	}
	// A session still wins over the caller's uid: root inside alice's
	// session is alice's, as systemd takes the session's owner.
	m.callerSessionFn = func(s dbus.Sender, _ string) (SessionRecord, bool) {
		var rec SessionRecord
		return rec, s == root && readJSON(sessionFile("c1"), &rec)
	}
	if uid, err := m.callerUser(root); err != nil || uid != 1000 {
		t.Errorf("user/self for root in alice's session: %d, %v; want 1000", uid, err)
	}
}

// loginctl prints the text alone; it was the bare id.
func TestNoSuchSessionSaysSo(t *testing.T) {
	err := errNoSuchSession("c9")
	if err.Name != "org.freedesktop.login1.NoSuchSession" || err.Error() != "No session 'c9' known" {
		t.Errorf("%s: %v", err.Name, err)
	}
}

// TestUnknownPropertyError: godbus's own name for it is no one else's.
func TestUnknownPropertyError(t *testing.T) {
	m, _ := exportBus(t)
	props, err := m.exportProps("/x", m.userPropsSpec(UserRecord{UID: 1000}), func(b *busProps) any { return b })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := props.Get(userIface, "Nope"); err == nil || err.Name != "org.freedesktop.DBus.Error.UnknownProperty" {
		t.Errorf("Get of an unknown property: %v", err)
	}
	if _, err := props.GetAll("no.Such"); err == nil || err.Name != "org.freedesktop.DBus.Error.UnknownInterface" {
		t.Errorf("GetAll of an unknown interface: %v", err)
	}
}
