package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5/prop"
	"golang.org/x/sys/unix"
)

// outsideEverySession makes every process read as sitting in the root
// cgroup for the length of the test. Where the tests run inside a real
// login session (the Jenkins agent on a Sunlight build machine is in
// /c2), the runner's own cgroup otherwise names one of the fixture's
// sessions, and every lookup by pid answers with that session.
func outsideEverySession(t *testing.T) {
	t.Helper()
	orig := readProcCgroup
	readProcCgroup = func(uint32) ([]byte, error) { return []byte("0::/\n"), nil }
	t.Cleanup(func() { readProcCgroup = orig })
}

// vlListFixture is a state directory with sessions c1 and c2 of uid
// 2001 (c2 wayland, user-early, on VT 2) and c9 (the test process's uid,
// led by the test process), users 2001 and the test process's uid, and
// seat0; and a server for it.
func vlListFixture(t *testing.T) (*manager, string) {
	t.Helper()
	m := usersBus(t)
	outsideEverySession(t)
	if os.Getuid() == 2001 {
		t.Skip("the fixture's other user is uid 2001")
	}
	for _, d := range []string{"sessions", "users", "seats"} {
		if err := os.MkdirAll(filepath.Join(stateRoot, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	me := uint32(os.Getuid())
	now := time.Now().UTC().Format(time.RFC3339)
	for _, rec := range []SessionRecord{
		{ID: "c1", UserID: 2001, UserName: "alice", SeatID: "seat0", CreatedAt: now},
		{ID: "c2", UserID: 2001, UserName: "alice", SeatID: "seat0", VTNr: 2, TTY: "tty2",
			Type: "wayland", Class: "user-early", Service: "gdm", Desktop: "GNOME",
			Remote: true, RemoteHost: "host.example", Scope: "c2", CreatedAt: now,
			ExtraDeviceAccess: []string{"render"}},
		{ID: "c9", UserID: me, UserName: "me", LeaderPID: uint32(os.Getpid()), Type: "tty", Class: "background"},
	} {
		if err := writeJSONAtomic(sessionFile(rec.ID), rec); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []UserRecord{
		{UID: 2001, Name: "alice", Slice: "user-2001.slice", RuntimePath: "/run/user/2001", CreatedAt: now},
		{UID: me, Name: "me"},
	} {
		if err := writeJSONAtomic(userFile(u.UID), u); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeJSONAtomic(filepath.Join(stateRoot, "seats", "seat0.json"), Seat{ID: "seat0"}); err != nil {
		t.Fatal(err)
	}
	return m, vlServe(t, m)
}

// vlCallRaw sends a call and returns every reply up to the one without
// "continues", or the first error.
func (v *vlClient) stream(method string, params any, more bool) []map[string]any {
	v.t.Helper()
	msg := map[string]any{"method": method}
	if params != nil {
		msg["parameters"] = params
	}
	if more {
		msg["more"] = true
	}
	b, _ := json.Marshal(msg)
	v.send(string(b))
	var out []map[string]any
	for {
		r, err := v.recv()
		if err != nil {
			v.t.Fatalf("%s: %v after %d replies", method, err, len(out))
		}
		out = append(out, r)
		if c, _ := r["continues"].(bool); !c {
			return out
		}
	}
}

func replyParams(r map[string]any) (ctx, rt map[string]any) {
	p, _ := r["parameters"].(map[string]any)
	ctx, _ = p["context"].(map[string]any)
	rt, _ = p["runtime"].(map[string]any)
	return ctx, rt
}

// continuesFlags is each reply's "continues", for comparing.
func continuesFlags(rs []map[string]any) string {
	var f []string
	for _, r := range rs {
		f = append(f, fmt.Sprint(r["continues"]))
	}
	return strings.Join(f, ",")
}

func TestVarlinkListSessionsStream(t *testing.T) {
	_, path := vlListFixture(t)
	v := vlDial(t, path)
	rs := v.stream("io.systemd.Login.ListSessions", nil, true)
	if len(rs) != 3 || continuesFlags(rs) != "true,true,<nil>" {
		t.Fatalf("replies %v", rs)
	}
	var ids []string
	for _, r := range rs {
		_, rt := replyParams(r)
		ids = append(ids, fmt.Sprint(rt["Id"]))
	}
	if strings.Join(ids, " ") != "c1 c2 c9" {
		t.Errorf("ids %v", ids)
	}

	ctx, rt := replyParams(rs[1])
	want := map[string]any{
		"UID": float64(2001), "Type": "wayland", "Class": "user_early", "Service": "gdm",
		"Desktop": "GNOME", "Seat": "seat0", "VTNr": float64(2), "TTY": "tty2",
		"Remote": true, "RemoteHost": "host.example",
	}
	for k, w := range want {
		if ctx[k] != w {
			t.Errorf("c2 context %s = %v, want %v", k, ctx[k], w)
		}
	}
	if fmt.Sprint(ctx["ExtraDeviceAccess"]) != "[render]" || ctx["PID"] != nil || ctx["Display"] != nil {
		t.Errorf("c2 context %v", ctx)
	}
	if rt["Scope"] != "c2" || rt["State"] != "active" || rt["Active"] != true || rt["IdleHint"] != false ||
		rt["LockedHint"] != false || rt["CanIdle"] != true || rt["CanLock"] != true || rt["Audit"] != nil ||
		rt["IdleSinceHint"] != nil {
		t.Errorf("c2 runtime %v", rt)
	}
	if ts, _ := rt["Timestamp"].(map[string]any); ts["realtime"] == nil || ts["monotonic"] == nil {
		t.Errorf("c2 Timestamp %v", rt["Timestamp"])
	}

	// The defaults: no type is unspecified, no class is user, and Remote
	// is always there.
	ctx, rt = replyParams(rs[0])
	if ctx["Type"] != "unspecified" || ctx["Class"] != "user" || ctx["Remote"] != false {
		t.Errorf("c1 context %v", ctx)
	}
	// A leader is a ProcessId; a background session cannot idle or lock.
	ctx, rt = replyParams(rs[2])
	pid, _ := ctx["PID"].(map[string]any)
	if pid["pid"] != float64(os.Getpid()) || rt["CanIdle"] != false || rt["CanLock"] != false || rt["Timestamp"] != nil {
		t.Errorf("c9 %v %v", ctx, rt)
	}
	if pid["pidfdId"] != nil && pid["bootId"] == nil {
		t.Errorf("pidfdId without bootId: %v", pid)
	}
}

// Without a filter the list needs "more"; with one, the call answers
// once, "more" or not, and an empty list is one empty reply.
func TestVarlinkListSessionsFilters(t *testing.T) {
	_, path := vlListFixture(t)
	v := vlDial(t, path)
	if _, e := v.call("io.systemd.Login.ListSessions", nil); e != vlErrExpectedMore {
		t.Errorf("no filter, no more: %q", e)
	}
	if _, e := v.call("io.systemd.Login.ListSessions", map[string]any{"Id": nil, "PID": nil}); e != vlErrExpectedMore {
		t.Errorf("null filters, no more: %q", e)
	}
	for _, more := range []bool{false, true} {
		rs := v.stream("io.systemd.Login.ListSessions", map[string]any{"Id": "c2"}, more)
		if _, rt := replyParams(rs[0]); len(rs) != 1 || rs[0]["continues"] != nil || rt["Id"] != "c2" {
			t.Errorf("Id c2, more %v: %v", more, rs)
		}
	}
	for name, tc := range map[string]struct {
		params map[string]any
		id     string
		err    string
	}{
		"self":          {map[string]any{"Id": "self"}, "c9", ""},
		"auto":          {map[string]any{"Id": "auto"}, "c9", ""},
		"by PID":        {map[string]any{"PID": os.Getpid()}, "c9", ""},
		"PID object":    {map[string]any{"PID": map[string]any{"pid": os.Getpid()}}, "c9", ""},
		"Id and PID":    {map[string]any{"Id": "c9", "PID": os.Getpid()}, "c9", ""},
		"two sessions":  {map[string]any{"Id": "c1", "PID": os.Getpid()}, "", "io.systemd.Login.NoSuchSession"},
		"no such":       {map[string]any{"Id": "c77"}, "", "io.systemd.Login.NoSuchSession"},
		"PID in none":   {map[string]any{"PID": 1}, "", "io.systemd.Login.NoSuchSession"},
		"other boot":    {map[string]any{"PID": map[string]any{"pid": os.Getpid(), "bootId": strings.Repeat("0", 31) + "1"}}, "", "io.systemd.Login.NoSuchSession"},
		"bad Id":        {map[string]any{"Id": "../x"}, "", vlErrInvalidParameter},
		"Id not string": {map[string]any{"Id": 1}, "", vlErrInvalidParameter},
		"PID 0":         {map[string]any{"PID": 0}, "", vlErrInvalidParameter},
		"unknown":       {map[string]any{"Seat": "seat0"}, "", vlErrInvalidParameter},
	} {
		p, e := v.call("io.systemd.Login.ListSessions", tc.params)
		rt, _ := p["runtime"].(map[string]any)
		if e != tc.err || tc.err == "" && rt["Id"] != tc.id {
			t.Errorf("%s: %q %v, want %q %q", name, e, p, tc.err, tc.id)
		}
	}

	// Empty: one reply, no parameters, as sd-varlink's terminator.
	for _, f := range []string{"c1", "c2", "c9"} {
		os.Remove(sessionFile(f))
	}
	rs := v.stream("io.systemd.Login.ListSessions", nil, true)
	if len(rs) != 1 || len(rs[0]) != 0 {
		t.Errorf("empty list: %v", rs)
	}
}

func TestVarlinkListUsers(t *testing.T) {
	_, path := vlListFixture(t)
	v := vlDial(t, path)
	rs := v.stream("io.systemd.Login.ListUsers", nil, true)
	if len(rs) != 2 || continuesFlags(rs) != "true,<nil>" {
		t.Fatalf("replies %v", rs)
	}
	var alice map[string]any
	var aliceRT map[string]any
	for _, r := range rs {
		if ctx, rt := replyParams(r); ctx["UID"] == float64(2001) {
			alice, aliceRT = ctx, rt
		}
	}
	if alice["Name"] != "alice" || alice["Slice"] != "user-2001.slice" || alice["RuntimePath"] != "/run/user/2001" ||
		alice["Linger"] != false || alice["GID"] == nil || alice["Service"] != "user-manager@2001" {
		t.Errorf("alice context %v", alice)
	}
	// c1 has no class, which is user, and goes before the user-early c2
	// though that is graphical: the display session (displaySessionIn).
	if fmt.Sprint(aliceRT["Sessions"]) != "[c1 c2]" || aliceRT["Display"] != "c1" || aliceRT["State"] != "active" ||
		aliceRT["Timestamp"] == nil {
		t.Errorf("alice runtime %v", aliceRT)
	}
	if _, e := v.call("io.systemd.Login.ListUsers", nil); e != vlErrExpectedMore {
		t.Errorf("no more: %q", e)
	}
	me := os.Getuid()
	for name, tc := range map[string]struct {
		params map[string]any
		uid    float64
		err    string
	}{
		"UID":         {map[string]any{"UID": 2001}, 2001, ""},
		"PID":         {map[string]any{"PID": os.Getpid()}, float64(me), ""},
		"UID and PID": {map[string]any{"UID": me, "PID": os.Getpid()}, float64(me), ""},
		"two users":   {map[string]any{"UID": 2001, "PID": os.Getpid()}, 0, "io.systemd.Login.NoSuchUser"},
		"no such":     {map[string]any{"UID": 4242}, 0, "io.systemd.Login.NoSuchUser"},
		"PID in none": {map[string]any{"PID": 1}, 0, "io.systemd.Login.NoSuchUser"},
		"UID -1":      {map[string]any{"UID": -1}, 0, vlErrInvalidParameter},
		"UID 65535":   {map[string]any{"UID": 65535}, 0, vlErrInvalidParameter},
		"UID max":     {map[string]any{"UID": uint32(0xFFFFFFFF)}, 0, vlErrInvalidParameter},
		"unknown":     {map[string]any{"Name": "alice"}, 0, vlErrInvalidParameter},
	} {
		p, e := v.call("io.systemd.Login.ListUsers", tc.params)
		ctx, _ := p["context"].(map[string]any)
		if e != tc.err || tc.err == "" && ctx["UID"] != tc.uid {
			t.Errorf("%s: %q %v, want %q %v", name, e, p, tc.err, tc.uid)
		}
	}
}

func TestVarlinkListSeats(t *testing.T) {
	fakeSeatCaps(t, true, true)
	_, path := vlListFixture(t)
	if err := writeJSONAtomic(filepath.Join(stateRoot, "seats", "seat1.json"), Seat{ID: "seat1"}); err != nil {
		t.Fatal(err)
	}
	v := vlDial(t, path)
	rs := v.stream("io.systemd.Login.ListSeats", nil, true)
	if len(rs) != 2 || continuesFlags(rs) != "true,<nil>" {
		t.Fatalf("replies %v", rs)
	}
	ctx, rt := replyParams(rs[0])
	// With the VT unknown the newest session on the seat is its active
	// one, as the D-Bus ActiveSession says.
	if ctx["Id"] != "seat0" || fmt.Sprint(rt["Sessions"]) != "[c1 c2]" || rt["ActiveSession"] != "c2" ||
		rt["CanTTY"] != true || rt["CanGraphical"] != true || rt["IdleHint"] != false {
		t.Errorf("seat0 %v %v", ctx, rt)
	}
	if _, rt := replyParams(rs[1]); rt["Sessions"] != nil || rt["ActiveSession"] != nil {
		t.Errorf("seat1 runtime %v", rt)
	}
	if _, e := v.call("io.systemd.Login.ListSeats", nil); e != vlErrExpectedMore {
		t.Errorf("no more: %q", e)
	}
	for name, tc := range map[string]struct {
		params map[string]any
		id     string
		err    string
	}{
		"seat1":   {map[string]any{"Id": "seat1"}, "seat1", ""},
		"no such": {map[string]any{"Id": "seat9"}, "", "io.systemd.Login.NoSuchSeat"},
		// c9, the test's session, has no seat.
		"self":    {map[string]any{"Id": "self"}, "", "io.systemd.Login.NoSuchSeat"},
		"bad":     {map[string]any{"Id": "../seat0"}, "", vlErrInvalidParameter},
		"unknown": {map[string]any{"Seat": "seat0"}, "", vlErrInvalidParameter},
	} {
		p, e := v.call("io.systemd.Login.ListSeats", tc.params)
		ctx, _ := p["context"].(map[string]any)
		if e != tc.err || tc.err == "" && ctx["Id"] != tc.id {
			t.Errorf("%s: %q %v, want %q %q", name, e, p, tc.err, tc.id)
		}
	}
	// Give c9 a seat: "self" finds it.
	if err := writeJSONAtomic(sessionFile("c9"), SessionRecord{ID: "c9", UserID: uint32(os.Getuid()),
		LeaderPID: uint32(os.Getpid()), SeatID: "seat1"}); err != nil {
		t.Fatal(err)
	}
	if p, e := v.call("io.systemd.Login.ListSeats", map[string]any{"Id": "self"}); e != "" {
		t.Errorf("self with a seat: %q", e)
	} else if ctx, _ := p["context"].(map[string]any); ctx["Id"] != "seat1" {
		t.Errorf("self with a seat: %v", p)
	}
}

func TestVarlinkListInhibitors(t *testing.T) {
	m, path := vlListFixture(t)
	v := vlDial(t, path)
	// "more" is required, and checked before the parameters.
	for _, params := range []map[string]any{nil, {"x": 1}} {
		if _, e := v.call("io.systemd.Login.ListInhibitors", params); e != vlErrExpectedMore {
			t.Errorf("no more, %v: %q", params, e)
		}
	}
	if rs := v.stream("io.systemd.Login.ListInhibitors", nil, true); len(rs) != 1 || len(rs[0]) != 0 {
		t.Errorf("none held: %v", rs)
	}
	if rs := v.stream("io.systemd.Login.ListInhibitors", map[string]any{"x": 1}, true); rs[0]["error"] != vlErrInvalidParameter {
		t.Errorf("a parameter: %v", rs)
	}
	for _, l := range []struct{ what, mode string }{
		{"handle-lid-switch:sleep", "block-weak"},
		{"shutdown", "delay"},
	} {
		end, _, err := m.inhibitors.add(l.what, "who", "", l.mode, 1000, uint32(os.Getpid()))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { end.Close() })
	}
	rs := v.stream("io.systemd.Login.ListInhibitors", nil, true)
	if len(rs) != 2 || continuesFlags(rs) != "true,<nil>" {
		t.Fatalf("replies %v", rs)
	}
	ctx, rt := replyParams(rs[0])
	if ctx["Id"] != "1" || fmt.Sprint(ctx["What"]) != "[sleep handle_lid_switch]" || ctx["Mode"] != "block_weak" ||
		ctx["Who"] != "who" || ctx["Why"] != nil || ctx["UID"] != float64(1000) {
		t.Errorf("first context %v", ctx)
	}
	pid, _ := rt["PID"].(map[string]any)
	since, _ := rt["Since"].(map[string]any)
	if pid["pid"] != float64(os.Getpid()) || since["realtime"] == nil || since["monotonic"] == nil {
		t.Errorf("first runtime %v", rt)
	}
	if ctx, _ := replyParams(rs[1]); fmt.Sprint(ctx["What"]) != "[shutdown]" || ctx["Mode"] != "delay" {
		t.Errorf("second context %v", ctx)
	}
}

// frameStream marks every reply but the last; the empty stream is {}.
func TestFrameStream(t *testing.T) {
	got, _ := frameStream([]any{1, 2, 3}, true, -1)
	want := []string{`{"parameters":1,"continues":true}`, `{"parameters":2,"continues":true}`, `{"parameters":3}`}
	for i := range want {
		if string(got[i]) != want[i]+"\x00" {
			t.Errorf("reply %d: %q, want %q", i, got[i], want[i])
		}
	}
	if got, _ := frameStream([]any{1}, false, -1); len(got) != 1 || string(got[0]) != `{"parameters":1}`+"\x00" {
		t.Errorf("one reply: %q", got)
	}
	if got, _ := frameStream(nil, true, 0); len(got) != 1 || string(got[0]) != "{}\x00" {
		t.Errorf("empty: %q", got)
	}
	// Not HTML: <, > and & go as they are.
	if got, _ := frameStream([]any{"<a&b>"}, false, -1); string(got[0]) != `{"parameters":"<a&b>"}`+"\x00" {
		t.Errorf("escaped: %q", got[0])
	}
}

// Framing stops at the limit: a list bigger than a peer's budget costs
// at most the budget to refuse, not the whole list.
func TestFrameStreamLimit(t *testing.T) {
	big := strings.Repeat("x", 1000)
	replies := make([]any, 1000)
	for i := range replies {
		replies[i] = big
	}
	if _, ok := frameStream(replies, true, 1<<20); !ok {
		t.Error("a 1 MB list refused under a 1 MiB+ limit")
	}
	if out, ok := frameStream(replies, true, 10_000); ok || out != nil {
		t.Error("a 1 MB list framed under a 10 kB limit")
	}
	var ms0, ms1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms0)
	frameStream(replies, true, 10_000)
	runtime.ReadMemStats(&ms1)
	if d := ms1.TotalAlloc - ms0.TotalAlloc; d > 200_000 {
		t.Errorf("refusing at 10 kB allocated %d bytes", d)
	}
}

// A streaming method that answers more than once to a call without
// "more" is a bug the dispatcher does not pass on: ExpectedMore.
func TestVarlinkDispatchStreamNeedsMore(t *testing.T) {
	s := newVarlinkServer(&manager{})
	s.streams["io.systemd.Login.ListSessions"] = func(*varlinkCall) ([]any, *varlinkError) { return []any{1, 2}, nil }
	peer := &varlinkPeer{uid: 1000}
	out := s.dispatch(&varlinkCall{Method: "io.systemd.Login.ListSessions", peer: peer})
	if len(out) != 1 || !strings.Contains(string(out[0]), vlErrExpectedMore) {
		t.Errorf("no more: %q", out)
	}
	if out := s.dispatch(&varlinkCall{Method: "io.systemd.Login.ListSessions", More: true, peer: peer}); len(out) != 2 {
		t.Errorf("more: %q", out)
	}
}

// A oneway List call is not run at all, and a List call waits for a
// build slot.
func TestVarlinkStreamOnewayAndSlots(t *testing.T) {
	_, path := vlListFixture(t)
	v := vlDial(t, path)
	runs := 0
	var mu sync.Mutex
	// Swapped in after the server was made: its map is read per call.
	srv := newVarlinkServer(&manager{})
	srv.streams["io.systemd.Login.ListSessions"] = func(*varlinkCall) ([]any, *varlinkError) {
		mu.Lock()
		runs++
		mu.Unlock()
		return nil, nil
	}
	if out := srv.dispatch(&varlinkCall{Method: "io.systemd.Login.ListSessions", Oneway: true, peer: &varlinkPeer{}}); out != nil || runs != 0 {
		t.Errorf("oneway: %q, %d runs", out, runs)
	}
	srv.dispatch(&varlinkCall{Method: "io.systemd.Login.ListSessions", More: true, peer: &varlinkPeer{}})
	if runs != 1 {
		t.Errorf("more: %d runs", runs)
	}

	// Every slot taken: the call waits; one freed: it is answered.
	for i := 0; i < cap(varlinkListSlots); i++ {
		varlinkListSlots <- struct{}{}
	}
	v.send(`{"method":"io.systemd.Login.ListSeats","more":true}`)
	_ = v.c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := v.br.ReadBytes(0); err == nil {
		t.Error("answered with every build slot taken")
	}
	<-varlinkListSlots
	if _, err := v.recv(); err != nil {
		t.Errorf("after a slot was freed: %v", err)
	}
	for i := 1; i < cap(varlinkListSlots); i++ {
		<-varlinkListSlots
	}
}

// bigSessions writes n sessions with long records, so a list of them
// is far more than a socket buffer holds.
func bigSessions(t testing.TB, n int) {
	ids := make([]string, 64)
	for i := range ids {
		ids[i] = fmt.Sprintf("%s-%d", strings.Repeat("x", 100), i)
	}
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("b%d", i)
		if err := writeJSONAtomic(sessionFile(id), SessionRecord{ID: id, UserID: 1000, SeatID: "seat0",
			Type: "tty", Class: "user", ExtraDeviceAccess: ids}); err != nil {
			t.Fatal(err)
		}
	}
}

// A peer that asks for the list and does not read it holds no lock: the
// server waits in write with sessionMu and the manager's lock free, and
// the peer gets the whole list once it reads.
func TestVarlinkListPeerNotReadingHoldsNoLock(t *testing.T) {
	m, path := vlListFixture(t)
	bigSessions(t, 400)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, _ := c.(*net.UnixConn).SyscallConn()
	raw.Control(func(fd uintptr) { _ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF, 4096) })
	if _, err := c.Write([]byte(`{"method":"io.systemd.Login.ListSessions","more":true}` + "\x00")); err != nil {
		t.Fatal(err)
	}
	// Let the server build the list and fill the socket.
	time.Sleep(300 * time.Millisecond)

	probe := func(name string, lock, unlock func()) {
		done := make(chan struct{})
		go func() { lock(); unlock(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s is held while a peer is written to", name)
		}
	}
	probe("sessionMu", sessionMu.Lock, sessionMu.Unlock)
	probe("the manager's lock", m.mu.Lock, m.mu.Unlock)
	probe("the inhibitor registry's lock", m.inhibitors.mu.Lock, m.inhibitors.mu.Unlock)

	// Another connection is served meanwhile.
	if _, e := vlDial(t, path).call("io.systemd.Login.ListSessions", map[string]any{"Id": "c1"}); e != "" {
		t.Errorf("a second peer: %q", e)
	}

	// The list is all there, the stream well formed.
	v := &vlClient{t: t, c: c, br: bufio.NewReader(c)}
	n := 0
	for {
		r, err := v.recv()
		if err != nil {
			t.Fatalf("after %d replies: %v", n, err)
		}
		n++
		if r["continues"] != true {
			break
		}
	}
	if n != 403 {
		t.Errorf("%d replies, want 403", n)
	}
}

// And the lists are made without sessionMu: a login in progress does not
// hold them up.
func TestVarlinkListWithoutSessionMu(t *testing.T) {
	_, path := vlListFixture(t)
	v := vlDial(t, path)
	sessionMu.Lock()
	defer sessionMu.Unlock()
	done := make(chan int, 1)
	go func() {
		n := 0
		for _, m := range []string{"ListSessions", "ListUsers", "ListSeats", "ListInhibitors"} {
			n += len(v.stream("io.systemd.Login."+m, nil, true))
		}
		done <- n
	}()
	select {
	case n := <-done:
		if n != 3+2+1+1 {
			t.Errorf("%d replies", n)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a List call waits for sessionMu")
	}
}

// A peer that never reads is cut off once the write timeout passes.
func TestVarlinkListWriteTimeout(t *testing.T) {
	orig := varlinkWriteTimeout
	varlinkWriteTimeout = 300 * time.Millisecond
	t.Cleanup(func() { varlinkWriteTimeout = orig })
	_, path := vlListFixture(t)
	bigSessions(t, 400)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	raw, _ := c.(*net.UnixConn).SyscallConn()
	raw.Control(func(fd uintptr) { _ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF, 4096) })
	if _, err := c.Write([]byte(`{"method":"io.systemd.Login.ListSessions","more":true}` + "\x00")); err != nil {
		t.Fatal(err)
	}
	// The timeout runs from the server's first write that finds no room,
	// not from the request: on a slow machine the list of 400 sessions
	// was not built a second after it (the CI runner), the drain below
	// then kept the server writing and nothing was cut. Wait for the
	// first bytes to arrive, and only then for the timeout to pass.
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		queued := 0
		raw.Control(func(fd uintptr) { queued, _ = unix.IoctlGetInt(int(fd), unix.SIOCINQ) })
		if queued > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the server sent nothing in 30s")
		}
	}
	time.Sleep(time.Second)
	// Drain: the stream ends cut short, by EOF or a reset.
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 1<<20)
	total := 0
	for {
		n, err := c.Read(buf)
		total += n
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("the connection of a peer that did not read is still open")
			}
			break
		}
	}
	if total >= 400*7000 {
		t.Errorf("read %d bytes: the whole list, want it cut short", total)
	}
}

// varlinkctl lists with --more and gets ExpectedMore without it.
func TestVarlinkctlList(t *testing.T) {
	if _, err := exec.LookPath("varlinkctl"); err != nil {
		t.Skip("no varlinkctl")
	}
	_, path := vlListFixture(t)
	out, err := exec.Command("varlinkctl", "call", "--more", path, "io.systemd.Login.ListSessions", "{}").CombinedOutput()
	if err != nil {
		t.Fatalf("varlinkctl call --more ListSessions: %v\n%s", err, out)
	}
	for _, id := range []string{`"c1"`, `"c2"`, `"c9"`, `"user_early"`} {
		if !strings.Contains(string(out), id) {
			t.Errorf("no %s in:\n%s", id, out)
		}
	}
	out, err = exec.Command("varlinkctl", "call", path, "io.systemd.Login.ListSessions", "{}").CombinedOutput()
	// varlinkctl names org.varlink.service.ExpectedMore in words; systemd
	// 257's prints the error's name.
	if err == nil || !(strings.Contains(string(out), "'more' flag") || strings.Contains(string(out), "ExpectedMore")) {
		t.Errorf("without --more: %v\n%s", err, out)
	}
	out, err = exec.Command("varlinkctl", "call", path, "io.systemd.Login.ListSessions", `{"Id":"c2"}`).CombinedOutput()
	if err != nil || !strings.Contains(string(out), `"wayland"`) {
		t.Errorf("Id c2 without --more: %v\n%s", err, out)
	}
	for _, m := range []string{"ListUsers", "ListSeats", "ListInhibitors"} {
		if out, err := exec.Command("varlinkctl", "call", "--more", path, "io.systemd.Login."+m, "{}").CombinedOutput(); err != nil {
			t.Errorf("varlinkctl call --more %s: %v\n%s", m, err, out)
		}
	}
	out, err = exec.Command("varlinkctl", "introspect", path, "io.systemd.Login").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "method ListInhibitors") {
		t.Errorf("introspect: %v\n%s", err, out)
	}
}

// What a ListSessions of 200 records costs, built and on the wire.
func BenchmarkVarlinkListSessions200(b *testing.B) {
	orig := stateRoot
	stateRoot = b.TempDir()
	b.Cleanup(func() { stateRoot = orig })
	os.MkdirAll(filepath.Join(stateRoot, "sessions"), 0o755)
	now := time.Now().UTC().Format(time.RFC3339)
	for i := 0; i < 200; i++ {
		id := fmt.Sprintf("c%d", i)
		writeJSONAtomic(sessionFile(id), SessionRecord{ID: id, UserID: 1000 + uint32(i%20), SeatID: "seat0",
			LeaderPID: uint32(os.Getpid()), TTY: "tty2", Type: "tty", Class: "user", Service: "login",
			RuntimePath: "/run/user/1000", CreatedAt: now})
	}
	s := newVarlinkServer(&manager{inhibitors: newInhibitRegistry()})
	call := &varlinkCall{Method: "io.systemd.Login.ListSessions", More: true, peer: &varlinkPeer{uid: 1000}}
	b.ResetTimer()
	bytes := 0
	for i := 0; i < b.N; i++ {
		out := s.dispatch(call)
		bytes = 0
		for _, f := range out {
			bytes += len(f)
		}
	}
	b.ReportMetric(float64(bytes), "bytes/list")
}

// Lists held for peers that are not root and do not read are bounded in
// total: past the budget a List call gets ENOBUFS, root's does not, and
// the budget comes back once the stalled peers are gone.
func TestVarlinkStreamBudget(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the budget is for peers that are not root")
	}
	orig, origWrite := varlinkStreamBudget, varlinkWriteTimeout
	// A slot's share is 3 MiB: one list of some 2.8 MB fits, and four
	// held leave too little for a fifth. None is given up meanwhile,
	// however long the next one takes to build.
	varlinkStreamBudget, varlinkWriteTimeout = 12<<20, time.Hour
	t.Cleanup(func() { varlinkStreamBudget, varlinkWriteTimeout = orig, origWrite })
	m, _ := vlListFixture(t)
	srv, path := vlServer(t, m)
	bigSessions(t, 400)

	var held []net.Conn
	for i := 0; i < 4; i++ {
		stalled, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := stalled.(*net.UnixConn).SyscallConn()
		raw.Control(func(fd uintptr) { _ = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_RCVBUF, 4096) })
		if _, err := stalled.Write([]byte(`{"method":"io.systemd.Login.ListSessions","more":true}` + "\x00")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { stalled.Close() }) // before the server waits for them
		held = append(held, stalled)
	}
	// Once the four lists are built and held, a fifth is refused.
	for deadline := time.Now().Add(2 * time.Minute); srv.streamBudgetLeft() >= 2<<20; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("four lists not held after 2 minutes: %d bytes left", srv.streamBudgetLeft())
		}
	}
	v := vlDial(t, path)
	rs := v.stream("io.systemd.Login.ListSessions", nil, true)
	if len(rs) != 1 || rs[0]["error"] != vlErrSystem {
		t.Fatalf("over the budget: %d replies, first %v", len(rs), rs[0]["error"])
	}
	if p, _ := rs[0]["parameters"].(map[string]any); p["errno"] != float64(unix.ENOBUFS) {
		t.Errorf("errno %v", p["errno"])
	}
	// The stalled peers gone, their share comes back.
	for _, c := range held {
		c.Close()
	}
	deadline := time.Now().Add(time.Minute)
	for {
		if rs := v.stream("io.systemd.Login.ListSessions", nil, true); len(rs) == 403 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the budget did not come back")
		}
		time.Sleep(50 * time.Millisecond)
	}
	// One list over a slot's share is refused whatever is free, and
	// framing it stopped at the share.
	varlinkStreamBudget = 4 << 20
	if rs := v.stream("io.systemd.Login.ListSessions", nil, true); len(rs) != 1 || rs[0]["error"] != vlErrSystem {
		t.Errorf("a list over the share: %d replies", len(rs))
	}
	varlinkStreamBudget = 12 << 20

	// A single reply is not counted.
	if _, e := v.call("io.systemd.Login.ListSessions", map[string]any{"Id": "b1"}); e != "" {
		t.Errorf("one session: %q", e)
	}

	// Root's lists are not counted.
	s := newVarlinkServer(&manager{})
	frames := [][]byte{make([]byte, 2<<20), {0}}
	out, release := s.reserveStream(&varlinkPeer{uid: 0}, frames)
	if len(out) != 2 || s.streamBytes != 0 {
		t.Errorf("root: %d frames, %d counted", len(out), s.streamBytes)
	}
	release()
	// A user's are, until released.
	out, release = s.reserveStream(&varlinkPeer{uid: 1000}, [][]byte{make([]byte, 1000), {0}})
	if len(out) != 2 || s.streamBytes != 1001 {
		t.Errorf("user: %d frames, %d counted", len(out), s.streamBytes)
	}
	release()
	if s.streamBytes != 0 {
		t.Errorf("released: %d counted", s.streamBytes)
	}
}

// The hints that live outside the record: LockedHint in the session's
// property table, a graphical session's IdleHint in the manager.
func TestVarlinkListSessionHints(t *testing.T) {
	m, path := vlListFixture(t)
	em := emitTestManager(t, &sink{})
	props, err := em.exportProps(sessionPath("c2"), prop.Map{sessionIface: {
		"LockedHint": {Value: true, Emit: prop.EmitFalse},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-time.Minute)
	m.mu.Lock()
	m.sessionProps = map[string]*busProps{"c2": props}
	m.idle = map[string]idleState{"c2": {idle: true, since: since}}
	m.mu.Unlock()
	p, e := vlDial(t, path).call("io.systemd.Login.ListSessions", map[string]any{"Id": "c2"})
	rt, _ := p["runtime"].(map[string]any)
	ts, _ := rt["IdleSinceHint"].(map[string]any)
	if e != "" || rt["LockedHint"] != true || rt["IdleHint"] != true ||
		ts["realtime"] != float64(since.UnixMicro()) || ts["monotonic"] == nil {
		t.Errorf("c2: %q %v", e, rt)
	}
}

// What a user's peer does not read waits in the kernel, and the send
// buffer bounds it: well under the ~200 KiB a default buffer queues.
func TestVarlinkUserSendBufferBounded(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root's connections keep the default buffer")
	}
	_, path := vlListFixture(t)
	bigSessions(t, 400)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(`{"method":"io.systemd.Login.ListSessions","more":true}` + "\x00")); err != nil {
		t.Fatal(err)
	}
	// Wait until the server has filled what it can: the queue stops
	// growing. Building 400 sessions takes a while under the race
	// detector on a slow runner.
	raw, _ := c.(*net.UnixConn).SyscallConn()
	queued, last, still := 0, -1, 0
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline) && still < 5; {
		time.Sleep(50 * time.Millisecond)
		raw.Control(func(fd uintptr) { queued, _ = unix.IoctlGetInt(int(fd), unix.SIOCINQ) })
		if queued > 0 && queued == last {
			still++
		} else {
			still = 0
		}
		last = queued
	}
	if queued == 0 {
		t.Fatal("nothing queued: the test did not reach the server's write")
	}
	if queued > 96<<10 {
		t.Errorf("%d bytes queued for a peer that does not read", queued)
	}
	t.Logf("%d bytes queued", queued)
}

// A pid whose process is no longer the one recorded is not given the
// new process's pidfd inode: a client pinning by it would trust the
// wrong process.
func TestVarlinkListPidfdIDOfRecordedProcessOnly(t *testing.T) {
	me := uint32(os.Getpid())
	now := pidfdID(me)
	if now == 0 {
		t.Skip("pidfds are not on pidfs here")
	}
	x := (&varlinkServer{m: &manager{}}).listCtx()
	if p := x.process(me, now); p.PidfdID != now {
		t.Errorf("the recorded process: pidfdId %d, want %d", p.PidfdID, now)
	}
	if p := x.process(me, now+1); p.PidfdID != 0 || p.PID != me {
		t.Errorf("another process on the pid: pidfdId %d", p.PidfdID)
	}
	if p := x.process(me, 0); p.PidfdID != now {
		t.Errorf("nothing recorded (an older record): pidfdId %d, want %d", p.PidfdID, now)
	}
	rec := SessionRecord{LeaderPID: me, LeaderPIDFDID: now + 1}
	if got := rec.leaderPIDFDID(); got != 0 {
		t.Errorf("D-Bus LeaderPIDFDId of a reused pid: %d", got)
	}
	rec.LeaderPIDFDID = now
	if got := rec.leaderPIDFDID(); got != now {
		t.Errorf("D-Bus LeaderPIDFDId: %d, want %d", got, now)
	}
}

// A process pinned by the PID filter that dies during the lookup does
// not answer: its number may be another's by then.
func TestVlStillPinned(t *testing.T) {
	if !vlStillPinned(-1) {
		t.Error("no pin")
	}
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	if err != nil {
		cmd.Process.Kill()
		t.Skip("no pidfd_open")
	}
	fd2, _ := unix.Dup(fd)
	if !vlStillPinned(fd) {
		t.Error("a live process")
	}
	cmd.Process.Kill()
	cmd.Wait()
	if vlStillPinned(fd2) {
		t.Error("a reaped process still pinned")
	}
}

// A process in no session (a user's service manager, a nohup'd job) is
// its own uid's when that user is logged in, as D-Bus GetUserByPID
// answers; a user who is not gets NoSuchUser.
func TestVarlinkListUsersByPIDOutsideSessions(t *testing.T) {
	_, path := vlListFixture(t)
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	v := vlDial(t, path)
	rs := v.stream("io.systemd.Login.ListUsers", map[string]any{"PID": cmd.Process.Pid}, false)
	if len(rs) != 1 || rs[0]["error"] != nil {
		t.Fatalf("a logged-in user's process outside sessions: %v", rs)
	}
	p, _ := rs[0]["parameters"].(map[string]any)
	ctx, _ := p["context"].(map[string]any)
	if ctx["UID"] != float64(os.Getuid()) {
		t.Errorf("UID %v, want %d (%v)", ctx["UID"], os.Getuid(), rs[0])
	}
	// That user not logged in: none.
	if err := os.Remove(userFile(uint32(os.Getuid()))); err != nil {
		t.Fatal(err)
	}
	if rs := v.stream("io.systemd.Login.ListUsers", map[string]any{"PID": cmd.Process.Pid}, false); len(rs) != 1 || rs[0]["error"] != "io.systemd.Login.NoSuchUser" {
		t.Errorf("a user not logged in: %v", rs)
	}
}

// A list asks no directory server about the users in it: one that is gone
// was waited for, two seconds for each user, by any caller, and four such
// calls kept every other List call out.
func TestVarlinkListUsersDoesNotAskLibc(t *testing.T) {
	m, path := vlListFixture(t)
	up, asked := stubNSS(t)
	for _, uid := range []uint32{70001, 70002} {
		if err := writeJSONAtomic(userFile(uid), UserRecord{UID: uid}); err != nil {
			t.Fatal(err)
		}
	}
	// The first is known from their login, which is a while ago.
	lookupUsername(70001)
	nssUsers.expire()
	up.Store(false)
	before := asked.Load()
	got := map[float64]string{}
	for _, r := range vlDial(t, path).stream("io.systemd.Login.ListUsers", nil, true) {
		ctx, _ := replyParams(r)
		uid, _ := ctx["UID"].(float64)
		got[uid] = fmt.Sprint(ctx["Name"], " ", ctx["GID"])
	}
	if n := asked.Load() - before; n != 0 {
		t.Errorf("libc was asked %d times", n)
	}
	if got[70001] != "ldapuser 70100" || got[70002] != "uid=70002 70002" {
		t.Errorf("users %v", got)
	}
	if users, err := m.ListUsers(); err != nil || len(users) != len(got) || asked.Load() != before {
		t.Errorf("over D-Bus: %v, %v, libc asked %d times", users, err, asked.Load()-before)
	}
}
