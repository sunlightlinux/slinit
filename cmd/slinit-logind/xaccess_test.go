package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/envfile"
	"golang.org/x/sys/unix"
)

// oneUID turns a set of at most one user into the old single-user form,
// -1 for none, for the tests written before xaccess.
func oneUID(t *testing.T, uids []uint32) int64 {
	t.Helper()
	switch len(uids) {
	case 0:
		return -1
	case 1:
		return int64(uids[0])
	}
	t.Errorf("more than one user granted: %v", uids)
	return int64(uids[0])
}

// resetDeviceAccess forgets what the ACLs were last computed from, so a
// test starts as a freshly started daemon does.
func resetDeviceAccess(t *testing.T) {
	t.Helper()
	reset := func() {
		uaccessMu.Lock()
		uaccessUser = map[string]int64{}
		uaccessGrants, uaccessGrantsSet = nil, false
		uaccessMu.Unlock()
	}
	reset()
	t.Cleanup(reset)
}

// fakeUdev is a udev database in a temporary directory, its nodes named
// /dev/<id>, and records each node's named users as last set.
type fakeUdev struct {
	dir    string
	set    map[string][]uint32
	writes int
}

func newFakeUdev(t *testing.T) *fakeUdev {
	t.Helper()
	f := &fakeUdev{dir: t.TempDir(), set: map[string][]uint32{}}
	oldDir, oldPath, oldSet, oldOn := udevRunDir, devNodePathFunc, setDeviceUsersFunc, uaccessEnabled
	t.Cleanup(func() {
		udevRunDir, devNodePathFunc, setDeviceUsersFunc, uaccessEnabled = oldDir, oldPath, oldSet, oldOn
	})
	udevRunDir, uaccessEnabled = f.dir, true
	devNodePathFunc = func(kind byte, maj, min string) (string, error) {
		return "/dev/" + string(kind) + maj + ":" + min, nil
	}
	setDeviceUsersFunc = func(path string, uids []uint32) error {
		f.set[path] = append([]uint32{}, uids...)
		f.writes++
		return nil
	}
	resetDeviceAccess(t)
	return f
}

// add puts a device into the index under each tag and writes its
// database entry: db is its lines (E:ID_SEAT=..., G:..., Q:...).
func (f *fakeUdev) add(t *testing.T, id string, tags []string, db string) {
	t.Helper()
	for _, tag := range tags {
		if err := os.MkdirAll(filepath.Join(f.dir, "tags", tag), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dir, "tags", tag, id), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if db != "" {
		os.MkdirAll(filepath.Join(f.dir, "data"), 0o755)
		if err := os.WriteFile(filepath.Join(f.dir, "data", id), []byte(db), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func (f *fakeUdev) users(id string) []uint32 { return f.set["/dev/"+id] }

func TestDeviceUsersUnion(t *testing.T) {
	card := deviceInfo{uaccess: true}
	render := deviceInfo{xaccess: []string{"render"}}
	both := deviceInfo{uaccess: true, xaccess: []string{"render", "debug-appliance"}}
	grants := []xaccessGrant{
		{1001, []string{"render"}},
		{1002, []string{"accel", "debug-appliance"}},
		{0, []string{"render"}},    // root: no entry
		{1000, []string{"render"}}, // also at the seat: once
		{1003, []string{"other"}},
	}
	for _, c := range []struct {
		name   string
		d      deviceInfo
		active int64
		want   []uint32
	}{
		{"card, user at the seat", card, 1000, []uint32{1000}},
		{"card, nobody at the seat", card, -1, []uint32{}},
		{"render node: xaccess only, not the seat's user", render, 1004, []uint32{1000, 1001}},
		{"both tags", both, 1004, []uint32{1000, 1001, 1002, 1004}},
		{"both tags, nobody at the seat", both, -1, []uint32{1000, 1001, 1002}},
	} {
		if got := deviceUsers(c.d, c.active, grants); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if got := deviceUsers(card, 1000, nil); !reflect.DeepEqual(got, []uint32{1000}) {
		t.Errorf("no grants: %v", got)
	}
}

// The ACL holds exactly the set: each user once, in order, with a mask;
// a set that changes drops whoever left it; named groups stay.
func TestGrantOnlyUsersSet(t *testing.T) {
	base := append(aclFromMode(0o660), aclEntry{aclGroup, 4, 44})
	got, err := grantOnlyUsers(base, []uint32{1002, 1000, 1002})
	if err != nil {
		t.Fatal(err)
	}
	want := []aclEntry{
		{aclUserObj, 6, aclUndefinedID},
		{aclUser, 6, 1000}, {aclUser, 6, 1002},
		{aclGroupObj, 6, aclUndefinedID},
		{aclGroup, 4, 44},
		{aclMask, 6, aclUndefinedID},
		{aclOther, 0, aclUndefinedID},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("grant {1000, 1002}:\n got %v\nwant %v", got, want)
	}
	next, _ := grantOnlyUsers(got, []uint32{1001, 1002})
	var users []uint32
	for _, e := range next {
		if e.tag == aclUser {
			users = append(users, e.id)
			if e.perm != aclRead|aclWrite {
				t.Errorf("uid %d perm %o", e.id, e.perm)
			}
		}
	}
	if !reflect.DeepEqual(users, []uint32{1001, 1002}) {
		t.Errorf("after {1001, 1002} the named users are %v", users)
	}
}

// The daemon's half: the seat's user and the xaccess sessions, as a
// union, each node rewritten only when its set can have changed.
func TestApplyDeviceAccessXaccess(t *testing.T) {
	f := newFakeUdev(t)
	f.add(t, "c226:0", []string{"uaccess"}, "E:ID_SEAT=seat0\nG:uaccess\nQ:uaccess\n")
	f.add(t, "c226:128", []string{"xaccess-render"}, "G:xaccess-render\nQ:xaccess-render\n")
	f.add(t, "c189:5", []string{"uaccess", "xaccess-debug-appliance"},
		"G:uaccess\nG:xaccess-debug-appliance\nQ:uaccess\nQ:xaccess-debug-appliance\n")
	// Tagged xaccess-render once, no longer: the index and G: still
	// name it, Q: does not, and systemd matches current tags.
	f.add(t, "c226:129", []string{"xaccess-render"}, "G:xaccess-render\nG:seat\nQ:seat\n")
	f.add(t, "c13:70", []string{"uaccess"}, "E:ID_SEAT=seat1\n")
	f.add(t, "+drm:card0", []string{"uaccess", "xaccess-render"}, "")

	check := func(step, id string, want ...uint32) {
		t.Helper()
		if want == nil {
			want = []uint32{}
		}
		got := f.users(id)
		if got == nil {
			got = []uint32{}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %s has %v, want %v", step, id, got, want)
		}
	}

	// Startup: every node set once.
	applyDeviceAccess(map[string]int64{"seat0": 1000, "seat1": -1}, nil, true)
	if f.writes != 4 {
		t.Errorf("startup wrote %d nodes, want the 4 with a node and a current tag", f.writes)
	}
	check("startup", "c226:0", 1000)
	check("startup", "c226:128")
	check("startup", "c189:5", 1000)
	check("startup", "c13:70")

	// A session of 1001 asking for render and debug-appliance, not at
	// the screen: the render node and the debug appliance, not the card.
	f.writes = 0
	grants := []xaccessGrant{{1001, []string{"render", "debug-appliance"}}}
	applyDeviceAccess(map[string]int64{"seat0": 1000, "seat1": -1}, grants, true)
	check("xaccess login", "c226:128", 1001)
	check("xaccess login", "c189:5", 1000, 1001)
	check("xaccess login", "c226:129") // tag no longer current
	check("xaccess login", "c226:0", 1000)
	if f.writes != 2 {
		t.Errorf("xaccess login wrote %d nodes, want 2 (render, debug)", f.writes)
	}

	// The same state again writes nothing.
	f.writes = 0
	applyDeviceAccess(map[string]int64{"seat0": 1000, "seat1": -1}, grants, true)
	if f.writes != 0 {
		t.Errorf("an unchanged state rewrote %d nodes", f.writes)
	}

	// Another user comes to the screen: the seat's nodes move, and the
	// xaccess session keeps the debug appliance. With one named user
	// per node (before xaccess) it lost it here.
	applyDeviceAccess(map[string]int64{"seat0": 1002}, grants, true)
	check("seat switch", "c226:0", 1002)
	check("seat switch", "c189:5", 1001, 1002)
	check("seat switch", "c226:128", 1001)
	applySeatAccess("seat0", 1003, true)
	check("seat switch by applySeatAccess", "c189:5", 1001, 1003)

	// Two sessions of the same user, then one ends: the grant stays.
	two := append(grants, xaccessGrant{1001, []string{"render"}})
	applyDeviceAccess(nil, two, true)
	applyDeviceAccess(nil, grants, true)
	check("one of two sessions ends", "c226:128", 1001)

	// The session ends: its grants go, the seat's user stays.
	applyDeviceAccess(map[string]int64{"seat0": 1003}, nil, true)
	check("release", "c226:128")
	check("release", "c189:5", 1003)

	// Root asks for render: root needs no entry.
	applyDeviceAccess(nil, sessionGrants([]SessionRecord{{UserID: 0, ExtraDeviceAccess: []string{"render"}}}), true)
	check("root", "c226:128")

	// Disabled (user instance, most tests): nothing is written.
	f.writes = 0
	uaccessEnabled = false
	applyDeviceAccess(map[string]int64{"seat0": 1005}, grants, true)
	if f.writes != 0 {
		t.Errorf("disabled still wrote %d nodes", f.writes)
	}
}

// The static nodes udev lists for a module not loaded yet (snd/seq,
// snd/timer) go to the seat's user too: opening one is what loads the
// module, so no device of theirs is in the tag index until somebody could.
func TestApplyDeviceAccessStaticNodes(t *testing.T) {
	f := newFakeUdev(t)
	dir := filepath.Join(f.dir, "static_node-tags", "uaccess")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(f.dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		`snd\x2fseq`:   "/dev/null", // stands in for a node with no device
		`snd\x2ftimer`: "/dev/zero", // one whose module has been loaded
		"file":         file,
		"gone":         filepath.Join(f.dir, "gone"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	devNodePathFunc = func(kind byte, maj, min string) (string, error) {
		if kind == 'c' && maj == "1" && min == "3" { // /dev/null
			return "", os.ErrNotExist
		}
		return "/dev/" + string(kind) + maj + ":" + min, nil
	}
	want := func(step string, writes int, uids ...uint32) {
		t.Helper()
		got, ok := f.set["/dev/null"]
		if !ok || len(got) != len(uids) || (len(uids) > 0 && !reflect.DeepEqual(got, uids)) {
			t.Errorf("%s: the static node has %v (set: %v), want %v", step, got, ok, uids)
		}
		if len(f.set) != 1 || f.writes != writes {
			t.Errorf("%s: %d writes, nodes %v; want %d writes, of the static node alone", step, f.writes, f.set, writes)
		}
	}
	applySeatAccess("seat0", 0, false)
	want("startup", 1)
	applySeatAccess("seat0", 1000, true)
	want("login", 2, 1000)
	applySeatAccess("seat0", 1000, true)
	want("no change", 2, 1000)
	applySeatAccess("seat0", 1001, true)
	want("another user", 3, 1001)
	// Static nodes name no seat; they are seat0's.
	applySeatAccess("seat1", 1002, true)
	want("another seat", 3, 1001)
	applySeatAccess("seat0", 0, false)
	want("logout", 4)
}

// What the daemon does on a login and a logout, end to end through the
// records it writes: rewriteCompatAggregates grants, the session record
// carries EXTRA_DEVICE_ACCESS in the quoting envFileValue gives it, and
// the hotplug helper reading those records grants the same set for a
// render node that appears afterwards.
func TestRecordsGrantXaccess(t *testing.T) {
	f := newFakeUdev(t)
	f.add(t, "c226:0", []string{"uaccess"}, "G:uaccess\n")
	f.add(t, "c226:128", []string{"xaccess-render"}, "G:xaccess-render\n")

	oldState, oldCompat, oldSeats, oldSessions, oldEnv := stateRoot, compatRoot, uaccessSeatsDir, uaccessSessionsDir, deviceEnvFunc
	t.Cleanup(func() {
		stateRoot, compatRoot, uaccessSeatsDir, uaccessSessionsDir, deviceEnvFunc = oldState, oldCompat, oldSeats, oldSessions, oldEnv
	})
	stateRoot, compatRoot = t.TempDir(), t.TempDir()
	uaccessSeatsDir, uaccessSessionsDir = filepath.Join(compatRoot, "seats"), filepath.Join(compatRoot, "sessions")
	oldVT := currentVT.Load()
	currentVT.Store(1)
	t.Cleanup(func() { currentVT.Store(oldVT) })
	for _, d := range []string{"sessions", "seats"} {
		os.MkdirAll(filepath.Join(stateRoot, d), 0o755)
	}
	os.WriteFile(filepath.Join(stateRoot, "seats", "seat0.json"), []byte(`{"id":"seat0"}`), 0o644)

	recs := []SessionRecord{
		{ID: "c1", UserID: 1000, SeatID: "seat0", VTNr: 1, Type: "wayland", Class: "user"},
		{ID: "c2", UserID: 1001, Type: "tty", Class: "user", ExtraDeviceAccess: []string{"render", "accel"}},
	}
	for _, r := range recs {
		if err := writeJSONAtomic(sessionFile(r.ID), r); err != nil {
			t.Fatal(err)
		}
		if err := writeCompatSessionFile(r); err != nil {
			t.Fatal(err)
		}
	}
	rewriteCompatAggregates()
	if got := f.users("c226:0"); !reflect.DeepEqual(got, []uint32{1000}) {
		t.Errorf("card: %v, want the user at the seat", got)
	}
	if got := f.users("c226:128"); !reflect.DeepEqual(got, []uint32{1001}) {
		t.Errorf("render node: %v, want the xaccess session's user", got)
	}
	b, _ := os.ReadFile(compatSessionFile("c2"))
	if !strings.Contains(string(b), "EXTRA_DEVICE_ACCESS=\"render accel\"\n") {
		t.Fatalf("c2's record:\n%s", b)
	}

	// The render node appears again (a driver reload): udev runs the
	// helper with the event's tags.
	deviceEnvFunc = func(k string) string {
		return map[string]string{"TAGS": ":xaccess-render:", "CURRENT_TAGS": ":xaccess-render:"}[k]
	}
	delete(f.set, "/dev/dri/renderD128")
	if err := uaccessDevice("/dev/dri/renderD128", ""); err != nil {
		t.Fatal(err)
	}
	if got := f.set["/dev/dri/renderD128"]; !reflect.DeepEqual(got, []uint32{1001}) {
		t.Errorf("hotplug helper: %v, want [1001]", got)
	}

	// Logout of c2: the record goes, and so does the grant.
	os.Remove(sessionFile("c2"))
	os.Remove(compatSessionFile("c2"))
	rewriteCompatAggregates()
	if got := f.users("c226:128"); len(got) != 0 {
		t.Errorf("render node after c2's logout: %v", got)
	}
	if got := f.users("c226:0"); !reflect.DeepEqual(got, []uint32{1000}) {
		t.Errorf("card after c2's logout: %v", got)
	}
}

// The hotplug helper's half: the session records, the event's tags.
func TestUaccessDeviceXaccess(t *testing.T) {
	seats, sessions := t.TempDir(), t.TempDir()
	oldSeats, oldSessions, oldSet, oldEnv, oldUdev := uaccessSeatsDir, uaccessSessionsDir, setDeviceUsersFunc, deviceEnvFunc, udevRunDir
	t.Cleanup(func() {
		uaccessSeatsDir, uaccessSessionsDir, setDeviceUsersFunc, deviceEnvFunc, udevRunDir = oldSeats, oldSessions, oldSet, oldEnv, oldUdev
	})
	uaccessSeatsDir, uaccessSessionsDir, udevRunDir = seats, sessions, t.TempDir()
	var got []uint32
	calls := 0
	setDeviceUsersFunc = func(_ string, uids []uint32) error { got = uids; calls++; return nil }
	write := func(dir, name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(seats, "seat0", "IS_SEAT0=1\nACTIVE=c1\nACTIVE_UID=1000\n")
	write(sessions, "c1", "UID=1000\nSTATE=active\n")
	write(sessions, "c2", "# This is private data. Do not parse.\nUID=1001\nSTATE=online\nEXTRA_DEVICE_ACCESS=\"render accel\"\n")
	write(sessions, "c3", "UID=1002\nSTATE=closing\nEXTRA_DEVICE_ACCESS=render\n")         // closing: skipped
	write(sessions, "c4", "UID=1003\nSTATE=online\nEXTRA_DEVICE_ACCESS=accel  render  \n") // systemd writes it unquoted
	write(sessions, "c5", "UID=0\nEXTRA_DEVICE_ACCESS=render\n")                           // root: no entry
	write(sessions, ".#c6.tmp", "UID=1006\nEXTRA_DEVICE_ACCESS=render\n")                  // being written
	write(sessions, "c7", "UID=1007\nEXTRA_DEVICE_ACCESS=\"../x /dev/sda\"\n")             // not IDs
	write(sessions, "c8", "UID=x\nEXTRA_DEVICE_ACCESS=render\n")                           // no valid UID
	write(sessions, "c9", "UID=1009\nEXTRA_DEVICE_ACCESS='debug-appliance'\n")

	for _, c := range []struct {
		name          string
		tags, current string
		want          []uint32
	}{
		{"render node", ":xaccess-render:", ":xaccess-render:", []uint32{1001, 1003}},
		{"render node on eudev (TAGS only)", ":xaccess-render:", "", []uint32{1001, 1003}},
		{"uaccess and render", ":uaccess:seat:xaccess-render:", ":uaccess:seat:xaccess-render:", []uint32{1000, 1001, 1003}},
		{"render tag no longer current", ":uaccess:xaccess-render:", ":uaccess:", []uint32{1000}},
		{"debug appliance", ":uaccess:xaccess-debug-appliance:", ":uaccess:xaccess-debug-appliance:", []uint32{1000, 1009}},
		{"uaccess only", ":uaccess:", ":uaccess:", []uint32{1000}},
	} {
		deviceEnvFunc = func(k string) string {
			return map[string]string{"TAGS": c.tags, "CURRENT_TAGS": c.current}[k]
		}
		got, calls = nil, 0
		if err := uaccessDevice("/dev/dri/renderD128", ""); err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if calls != 1 || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %d calls, users %v, want %v", c.name, calls, got, c.want)
		}
	}

	// Run by hand: no event environment, so the tags come from udev's
	// database by the node's device number (/dev/null is c1:3).
	deviceEnvFunc = func(string) string { return "" }
	os.MkdirAll(filepath.Join(udevRunDir, "data"), 0o755)
	write(filepath.Join(udevRunDir, "data"), "c1:3", "E:ID_SEAT=seat0\nG:xaccess-accel\n")
	if _, err := os.Stat("/dev/null"); err == nil {
		got = nil
		if err := uaccessDevice("/dev/null", ""); err != nil || !reflect.DeepEqual(got, []uint32{1001, 1003}) {
			t.Errorf("from the database: %v, users %v", err, got)
		}
	}
}

// The daemon ends a session (removing its record and rewriting the ACL)
// while the helper is writing the set it computed before: the helper
// reads the records again and does not leave the stale user behind.
func TestUaccessDeviceRecordsMoveDuringWrite(t *testing.T) {
	seats, sessions := t.TempDir(), t.TempDir()
	oldSeats, oldSessions, oldSet, oldEnv := uaccessSeatsDir, uaccessSessionsDir, setDeviceUsersFunc, deviceEnvFunc
	t.Cleanup(func() {
		uaccessSeatsDir, uaccessSessionsDir, setDeviceUsersFunc, deviceEnvFunc = oldSeats, oldSessions, oldSet, oldEnv
	})
	uaccessSeatsDir, uaccessSessionsDir = seats, sessions
	if err := os.WriteFile(filepath.Join(sessions, "c2"), []byte("UID=1001\nEXTRA_DEVICE_ACCESS=render\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deviceEnvFunc = func(k string) string {
		return map[string]string{"TAGS": ":xaccess-render:", "CURRENT_TAGS": ":xaccess-render:"}[k]
	}
	var writes [][]uint32
	setDeviceUsersFunc = func(_ string, uids []uint32) error {
		writes = append(writes, uids)
		if len(writes) == 1 {
			os.Remove(filepath.Join(sessions, "c2")) // the daemon, in between
		}
		return nil
	}
	if err := uaccessDevice("/dev/dri/renderD128", ""); err != nil {
		t.Fatal(err)
	}
	if len(writes) != 2 || len(writes[1]) != 0 {
		t.Errorf("writes %v, want the stale [1001] then []", writes)
	}

	// Records that keep moving: three writes at most.
	n := 0
	setDeviceUsersFunc = func(_ string, uids []uint32) error {
		n++
		name := filepath.Join(sessions, "c2")
		if len(uids) == 0 {
			os.WriteFile(name, []byte("UID=1001\nEXTRA_DEVICE_ACCESS=render\n"), 0o644)
		} else {
			os.Remove(name)
		}
		return nil
	}
	if err := uaccessDevice("/dev/dri/renderD128", ""); err != nil || n != 3 {
		t.Errorf("flapping records: %v, %d writes, want 3", err, n)
	}
}

// A failed write takes every named user away, as systemd's builtin
// resets the ACL, and the error is reported.
func TestApplyDeviceUsersResetsOnError(t *testing.T) {
	old := setDeviceUsersFunc
	t.Cleanup(func() { setDeviceUsersFunc = old })
	var calls [][]uint32
	boom := errors.New("boom")
	setDeviceUsersFunc = func(_ string, uids []uint32) error {
		calls = append(calls, uids)
		if len(uids) > 0 {
			return boom
		}
		return nil
	}
	if err := applyDeviceUsers("/dev/x", []uint32{1000}); !errors.Is(err, boom) {
		t.Errorf("error %v", err)
	}
	if len(calls) != 2 || calls[1] != nil {
		t.Errorf("calls %v, want the grant then a reset", calls)
	}
	calls = nil
	if err := applyDeviceUsers("/dev/x", nil); err != nil || len(calls) != 1 {
		t.Errorf("revoke: %v %v", err, calls)
	}
}

func TestGrantsDiff(t *testing.T) {
	a := []xaccessGrant{{1001, []string{"render", "accel"}}, {1002, []string{"render"}}}
	b := []xaccessGrant{{1002, []string{"render"}}, {1001, []string{"render", "debug"}}}
	got := grantsDiff(a, b)
	if !reflect.DeepEqual(got, map[string]bool{"accel": true, "debug": true}) {
		t.Errorf("diff %v", got)
	}
	if d := grantsDiff(a, a); len(d) != 0 {
		t.Errorf("no change: %v", d)
	}
}

// What envFileValue writes, envfile.Map reads back, and what systemd
// writes unquoted reads the same.
func TestParseEnvFile(t *testing.T) {
	values := []string{"render", "render accel", `a "quoted" \ word`, "$HOME `x`", "tab\tend", "multi\nline", "it's", "trailing  "}
	for _, v := range values {
		var b strings.Builder
		writeEnvAssignment(&b, "K", v)
		b.WriteString("OTHER=1\n")
		got := envfile.Map([]byte(b.String()))
		if got["K"] != v || got["OTHER"] != "1" {
			t.Errorf("%q written as %q read back as %q (OTHER %q)", v, b.String(), got["K"], got["OTHER"])
		}
	}
	for in, want := range map[string]map[string]string{
		"A=x y  \nB = z\n":                       {"A": "x y", "B": "z"},
		"# c\n;c\nA=1\n#B=2":                     {"A": "1"},
		"A='a b'\nB=\"c\\d\"":                    {"A": "a b", "B": `c\d`},
		"A=a\\\nb\n":                             {"A": "ab"},
		"A=\"open":                               {"A": "open"},
		"1A=x\nA-B=y\nno equals\nC=":             {"C": ""},
		"A=1\nA=2\n":                             {"A": "2"},
		"EXTRA_DEVICE_ACCESS=\"render accel\"\n": {"EXTRA_DEVICE_ACCESS": "render accel"},
	} {
		if got := envfile.Map([]byte(in)); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v, want %v", in, got, want)
		}
	}
}

// The late rule runs the helper for xaccess-tagged devices too, as
// systemd's 73-seat-late.rules runs its builtin, and the tagging rule
// tags the devices systemd gives xaccess IDs.
func TestRulesXaccess(t *testing.T) {
	late, err := os.ReadFile("../../data/udev/rules.d/73-slinit-seat-late.rules")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(late), `LABEL="slinit_access_run"`+"\n"+`ENV{MAJOR}!="", RUN{program}+=`) {
		t.Error("73-slinit-seat-late.rules does not run the helper")
	}
	tagging, err := os.ReadFile("../../data/udev/rules.d/70-slinit-uaccess.rules")
	if err != nil {
		t.Fatal(err)
	}
	// Every tag 70- adds that needs the helper has an exact TAG== line
	// in 73- leading to it: eudev, Sunlight's udev, matches TAG== with
	// strcmp, so a glob or an "a|b" list there matches nothing (it did,
	// for every uaccess device, between 230abc42 and the fix).
	for _, tag := range append([]string{"uaccess"}, regexp.MustCompile(`TAG\+="(xaccess-[^"]+)"`).FindAllString(string(tagging), -1)...) {
		tag = strings.TrimSuffix(strings.TrimPrefix(tag, `TAG+="`), `"`)
		if !strings.Contains(string(late), `TAG=="`+tag+`", GOTO="slinit_access_run"`) {
			t.Errorf("73-slinit-seat-late.rules has no exact line for %s", tag)
		}
	}
	files, _ := filepath.Glob("../../data/udev/rules.d/*.rules")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			for _, m := range regexp.MustCompile(`TAG=="([^"]*)"`).FindAllStringSubmatch(line, -1) {
				if strings.ContainsAny(m[1], "|*?[") {
					t.Errorf("%s:%d: TAG==%q matches nothing on eudev", filepath.Base(f), i+1, m[1])
				}
			}
		}
	}
	for _, tag := range []string{"xaccess-render", "xaccess-accel", "xaccess-debug-appliance"} {
		if !strings.Contains(string(tagging), fmt.Sprintf(`TAG+="%s"`, tag)) {
			t.Errorf("70-slinit-uaccess.rules does not tag %s", tag)
		}
	}
}

// inMountNSMapped is inMountNS with the caller's subordinate uids mapped
// too (unshare --map-auto), so an ACL can name a user other than root.
// It skips where there are none to map.
func inMountNSMapped(t *testing.T) bool {
	t.Helper()
	if os.Getenv("SLINIT_LOGIND_TEST_NS") == t.Name() {
		return true
	}
	if testing.Short() {
		t.Skip("namespace test skipped under -short")
	}
	if err := exec.Command("unshare", "-Urm", "--map-auto", "mount", "-t", "tmpfs", "none", "/run").Run(); err != nil {
		t.Skipf("cannot mount in a user namespace with mapped uids here: %v", err)
	}
	cmd := exec.Command("unshare", "-Urm", "--map-auto", os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), "SLINIT_LOGIND_TEST_NS="+t.Name())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("in the namespace: %v\n%s", err, out)
	}
	t.Logf("in the namespace:\n%s", out)
	return false
}

// nodeUsers reads the named users a file's ACL gives read/write to.
func nodeUsers(t *testing.T, path string) []uint32 {
	t.Helper()
	buf := make([]byte, 4096)
	n, err := unix.Getxattr(path, aclXattr, buf)
	if errors.Is(err, unix.ENODATA) {
		return []uint32{}
	}
	if err != nil {
		t.Fatalf("getxattr %s: %v", path, err)
	}
	acl, err := decodeACL(buf[:n])
	if err != nil {
		t.Fatal(err)
	}
	out := []uint32{}
	for _, e := range acl {
		if e.tag == aclUser && e.perm&(aclRead|aclWrite) == aclRead|aclWrite {
			out = append(out, e.id)
		}
	}
	return out
}

// The whole path, with the kernel's ACLs: a Varlink login of uid 1000
// asking for "render" gives it read/write on a node udev tagged
// xaccess-render (a file on tmpfs stands in for the device), the
// hotplug helper agrees, and the logout takes it back.
func TestXaccessVarlinkLoginGrantsACL(t *testing.T) {
	if !inMountNSMapped(t) {
		return
	}
	m := nsLogind(t)
	runSlinitctl = func(...string) error { return nil } // no PID 1 here
	compatRoot = "/run/systemd"
	uaccessSeatsDir, uaccessSessionsDir = "/run/systemd/seats", "/run/systemd/sessions"
	os.MkdirAll(uaccessSeatsDir, 0o755)
	uaccessEnabled = true
	udevRunDir = "/run/udev"
	os.MkdirAll("/run/udev/tags/xaccess-render", 0o755)
	os.MkdirAll("/run/udev/data", 0o755)
	os.WriteFile("/run/udev/tags/xaccess-render/c226:128", nil, 0o644)
	os.WriteFile("/run/udev/data/c226:128", []byte("E:ID_SEAT=seat0\nG:xaccess-render\nQ:xaccess-render\n"), 0o644)
	os.MkdirAll("/run/dev/dri", 0o755)
	node := "/run/dev/dri/renderD128"
	if err := os.WriteFile(node, nil, 0o660); err != nil {
		t.Fatal(err)
	}
	devNodePathFunc = func(kind byte, maj, min string) (string, error) {
		if string(kind)+maj+":"+min == "c226:128" {
			return node, nil
		}
		return "", errors.New("no such device")
	}
	if err := setDeviceUsers(node, []uint32{4242}); err != nil {
		t.Skipf("no POSIX ACLs on tmpfs here: %v", err)
	}
	if err := setDeviceUsers(node, nil); err != nil {
		t.Fatal(err)
	}

	vl, err := m.startVarlink()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { vl.close(); vl.wg.Wait() })
	v := vlDial(t, varlinkSocketPath)
	p, e := v.call("io.systemd.Login.CreateSession", map[string]any{
		"UID": 1000, "PID": map[string]any{"pid": nsLeader(t)}, "Service": "login",
		"Type": "tty", "Class": "user", "ExtraDeviceAccess": []string{"render"},
	})
	if e != "" {
		t.Fatalf("CreateSession: %s %v", e, p)
	}
	id, _ := p["Id"].(string)
	if got := nodeUsers(t, node); !reflect.DeepEqual(got, []uint32{1000}) {
		t.Fatalf("after the login the node's users are %v, want [1000]", got)
	}

	// A second login, without ExtraDeviceAccess: nothing more.
	p2, e := v.call("io.systemd.Login.CreateSession", map[string]any{
		"UID": 1001, "PID": map[string]any{"pid": nsLeader(t)}, "Service": "login",
		"Type": "tty", "Class": "user",
	})
	if e != "" {
		t.Fatalf("second CreateSession: %s %v", e, p2)
	}
	if got := nodeUsers(t, node); !reflect.DeepEqual(got, []uint32{1000}) {
		t.Errorf("after a login without xaccess the node's users are %v", got)
	}

	// The hotplug helper, from the records, sets the same.
	if err := setDeviceUsers(node, nil); err != nil {
		t.Fatal(err)
	}
	deviceEnvFunc = func(k string) string {
		return map[string]string{"TAGS": ":xaccess-render:", "CURRENT_TAGS": ":xaccess-render:"}[k]
	}
	// The helper takes only /dev paths; it is given the stand-in's.
	if err := applyDeviceUsers(node, deviceUsers(helperDevice("/dev/dri/renderD128", "seat0"),
		seatActiveUID("seat0"), recordGrants(uaccessSessionsDir))); err != nil {
		t.Fatal(err)
	}
	if got := nodeUsers(t, node); !reflect.DeepEqual(got, []uint32{1000}) {
		t.Errorf("hotplug helper from the records: %v", got)
	}

	orig := varlinkPeerSession
	varlinkPeerSession = func(uint32, uint32) string { return id }
	t.Cleanup(func() { varlinkPeerSession = orig })
	if _, e := v.call("io.systemd.Login.ReleaseSession", map[string]any{"Id": id}); e != "" {
		t.Fatalf("ReleaseSession: %s", e)
	}
	if got := nodeUsers(t, node); len(got) != 0 {
		t.Errorf("after the logout the node's users are %v", got)
	}
}
