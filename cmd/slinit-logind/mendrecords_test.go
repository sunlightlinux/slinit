package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// The start of main over the records: what cannot be used goes, with the
// record sd-login reads, and what can stays as it is.
func TestRestartWithUnusableRecords(t *testing.T) {
	m := restartRoots(t)
	put := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bad := map[string]string{
		"c1": `{"id":"c1","user_id":42`,       // cut short
		"c2": ``,                              // empty
		"c3": `{"id":"c3","user_id":"alice"}`, // a field of another type
		"c4": `{"id":"c5","user_id":4242}`,    // another session's
	}
	for id, text := range bad {
		put(sessionFile(id), text)
		put(compatSessionFile(id), "UID=4242\nACTIVE=1\n")
	}
	const good = `{"id":"c6","user_id":4243,"user_name":"bob","leader_pid":1,"runtime_path":"/run/user/4243","created_at":"then","a_later_field":7}`
	put(sessionFile("c6"), good)
	put(compatSessionFile("c6"), "UID=4243\n")
	put(userFile(4242), `{"uid":`)
	put(compatUserFile(4242), "NAME=alice\n")
	put(userFile(4243), `[]`)
	// A program of a dropped session still runs in its scope.
	scope := makeScope(t, sessionCgroupRoot, "c1", true)

	mendRecords()
	m.sweepOrphanScopes()

	for id := range bad {
		if fileExists(sessionFile(id)) || fileExists(compatSessionFile(id)) {
			t.Errorf("session %s, whose record cannot be used, is still there", id)
		}
	}
	if b, _ := os.ReadFile(sessionFile("c6")); string(b) != good {
		t.Errorf("the good record is now %q", b)
	}
	if !fileExists(compatSessionFile("c6")) {
		t.Error("the good session's compat record went")
	}
	if fileExists(userFile(4242)) || fileExists(compatUserFile(4242)) {
		t.Error("user 4242, with no session and no usable record, is still there")
	}
	var bob UserRecord
	if !readJSON(userFile(4243), &bob) || bob.UID != 4243 || bob.Name != "bob" ||
		bob.RuntimePath != "/run/user/4243" || bob.CreatedAt != "then" {
		t.Errorf("user 4243 has %+v, want one made from session c6", bob)
	}
	if !fileExists(scope) {
		t.Error("a scope with a process in it was removed")
	}
}

// A daemon that ended between writing the first session and its user.
func TestRestartWithoutTheUserRecord(t *testing.T) {
	restartRoots(t)
	writeLeaderRecord(t, "c1", 1, 0)
	mendRecords()
	var u UserRecord
	if !readJSON(userFile(4242), &u) || u.UID != 4242 {
		t.Errorf("user of session c1: %+v, want uid 4242", u)
	}
}

// The start of the daemon mends the records before it puts them on the bus:
// no object for a session that cannot be used, and one for the user of a
// session whose own record was lost.
func TestStartMendsTheRecordsFirst(t *testing.T) {
	leader := liveLeader(t) // before the roots: killed after its watch has stopped
	m := restartRoots(t)
	addr := dbustest.PrivateBus(t)
	m.conn = busConn(t, addr)
	writeLeaderRecord(t, "c1", leader, 0)
	if err := os.WriteFile(sessionFile("c2"), []byte(`{"id":"c9","user_id":4242}`), 0o644); err != nil {
		t.Fatal(err)
	}

	m.adoptSessions()

	if fileExists(sessionFile("c2")) {
		t.Error("the record of c2, which cannot be used, is still there")
	}
	client := busConn(t, addr)
	onBus := func(p dbus.ObjectPath, ifc string) error {
		var all map[string]dbus.Variant
		return client.Object(m.conn.Names()[0], p).Call("org.freedesktop.DBus.Properties.GetAll", 0, ifc).Store(&all)
	}
	if err := onBus(sessionPath("c1"), sessionIface); err != nil {
		t.Errorf("session c1: %v", err)
	}
	if err := onBus(userPath(4242), userIface); err != nil {
		t.Errorf("the user of session c1: %v", err)
	}
	if err := onBus(sessionPath("c9"), sessionIface); err == nil {
		t.Error("the unusable record of c2 is on the bus as c9")
	}
}
