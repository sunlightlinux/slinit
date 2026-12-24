package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// inotifyEvent is one event read back: the name it concerns and its mask.
type inotifyEvent struct {
	name string
	mask uint32
}

// watch starts an inotify instance on dirs with mask and returns a
// function that drains what has arrived so far, with the directory each
// event came from prefixed to its name.
func watch(t *testing.T, mask uint32, dirs ...string) func() []inotifyEvent {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatalf("inotify_init1: %v", err)
	}
	t.Cleanup(func() { unix.Close(fd) })
	wds := map[int32]string{}
	for _, d := range dirs {
		wd, err := unix.InotifyAddWatch(fd, d, mask)
		if err != nil {
			t.Fatalf("inotify_add_watch %s: %v", d, err)
		}
		wds[int32(wd)] = filepath.Base(d)
	}
	return func() []inotifyEvent {
		var out []inotifyEvent
		buf := make([]byte, 64*1024)
		// Give the kernel a moment: the writes are synchronous, but
		// polling keeps a slow runner from reading an empty queue.
		pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		_, _ = unix.Poll(pfd, 200)
		for {
			n, err := unix.Read(fd, buf)
			if n <= 0 || err != nil {
				return out
			}
			for off := 0; off+unix.SizeofInotifyEvent <= n; {
				ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
				name := string(bytes.TrimRight(buf[off+unix.SizeofInotifyEvent:off+unix.SizeofInotifyEvent+int(ev.Len)], "\x00"))
				out = append(out, inotifyEvent{name: wds[ev.Wd] + "/" + name, mask: ev.Mask})
				off += unix.SizeofInotifyEvent + int(ev.Len)
			}
		}
	}
}

func TestWriteFileAtomicAnnouncesOnlyByRename(t *testing.T) {
	dir := t.TempDir()
	drain := watch(t, unix.IN_CREATE|unix.IN_MODIFY|unix.IN_CLOSE_WRITE|unix.IN_MOVED_TO|unix.IN_DELETE, dir)
	target := filepath.Join(dir, "c1")
	base := filepath.Base(dir) + "/"

	for i, content := range []string{"UID=1000\nACTIVE=1\n", "UID=1000\nACTIVE=0\n"} {
		if err := writeFileAtomic(target, []byte(content), 0644); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != content {
			t.Fatalf("write %d: read back %q, %v; want %q", i, got, err, content)
		}
		moved := 0
		for _, ev := range drain() {
			name := strings.TrimPrefix(ev.name, base)
			switch {
			case name == "c1" && ev.mask&unix.IN_MOVED_TO != 0:
				moved++
			case name == "c1":
				// Created, modified or closed in place: what a monitor
				// cannot see, and what the old writer did.
				t.Errorf("write %d: event %#x on the record itself", i, ev.mask)
			case !strings.HasPrefix(name, ".#c1."):
				t.Errorf("write %d: event on %q, not a hidden temporary of c1", i, name)
			}
		}
		if moved != 1 {
			t.Errorf("write %d: %d IN_MOVED_TO on the record, want 1", i, moved)
		}
	}

	st, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0644 {
		t.Errorf("mode %v, want 0644: the session's unprivileged processes read it", st.Mode().Perm())
	}
	assertOnly(t, dir, "c1")
}

func TestWriteFileAtomicLeavesNothingOnFailure(t *testing.T) {
	dir := t.TempDir()
	// A directory where the record goes: the rename fails.
	if err := os.Mkdir(filepath.Join(dir, "c1"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := writeFileAtomic(filepath.Join(dir, "c1"), []byte("x"), 0644); err == nil {
		t.Fatal("renaming over a directory succeeded")
	}
	assertOnly(t, dir, "c1")
	if err := writeFileAtomic(filepath.Join(dir, "missing", "c2"), []byte("x"), 0644); err == nil {
		t.Fatal("writing into a missing directory succeeded")
	}
}

func assertOnly(t *testing.T, dir string, names ...string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ents {
		got = append(got, e.Name())
	}
	if strings.Join(got, " ") != strings.Join(names, " ") {
		t.Errorf("%s holds %v, want %v (a temporary file left behind?)", dir, got, names)
	}
}

// The records a session's creation writes are each announced the way
// sd_login_monitor watches for them: IN_MOVED_TO, nothing else.
func TestCompatRecordsWakeLoginMonitors(t *testing.T) {
	origState, origCompat := stateRoot, compatRoot
	stateRoot, compatRoot = t.TempDir(), t.TempDir()
	t.Cleanup(func() { stateRoot, compatRoot = origState, origCompat })

	for _, d := range []string{"sessions", "users", "seats"} {
		if err := os.MkdirAll(filepath.Join(compatRoot, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeJSONAtomic(filepath.Join(stateRoot, "seats", "seat0.json"), struct {
		ID string `json:"id"`
	}{"seat0"}); err != nil {
		t.Fatal(err)
	}
	rec := SessionRecord{
		ID: "c1", UserID: 1000, UserName: "alice", LeaderPID: 4242, SeatID: "seat0", VTNr: 2,
		Type: "wayland", Class: "user", RuntimePath: "/run/user/1000",
		CreatedAt: time.Unix(1700000000, 0).UTC().Format(time.RFC3339),
	}
	if err := writeJSONAtomic(filepath.Join(stateRoot, "sessions", "c1.json"), rec); err != nil {
		t.Fatal(err)
	}

	prevVT := currentVT.Load()
	t.Cleanup(func() { currentVT.Store(prevVT) })
	currentVT.Store(2)

	// What sd_login_monitor_new(NULL) asks of the kernel.
	drain := watch(t, unix.IN_MOVED_TO|unix.IN_DELETE,
		filepath.Join(compatRoot, "sessions"), filepath.Join(compatRoot, "users"),
		filepath.Join(compatRoot, "seats"))

	if err := writeCompatSession(rec); err != nil {
		t.Fatalf("writeCompatSession: %v", err)
	}
	seen := map[string]bool{}
	for _, ev := range drain() {
		seen[ev.name] = true
	}
	for _, want := range []string{"sessions/c1", "users/1000", "seats/seat0"} {
		if !seen[want] {
			t.Errorf("no IN_MOVED_TO for %s: a login monitor would not learn of the session (saw %v)", want, seen)
		}
	}

	// Nothing to tell, nobody woken.
	rewriteCompatAggregates()
	if evs := drain(); len(evs) != 0 {
		t.Errorf("records that say the same were announced: %v", evs)
	}
	// And again for a change to an existing record, the VT-switch case.
	currentVT.Store(3)
	rewriteCompatAggregates()
	seen = map[string]bool{}
	for _, ev := range drain() {
		seen[ev.name] = true
	}
	if !seen["users/1000"] || !seen["seats/seat0"] {
		t.Errorf("rewriting the aggregates announced %v, want users/1000 and seats/seat0", seen)
	}

	b, err := os.ReadFile(filepath.Join(compatRoot, "users", "1000"))
	if err != nil || !strings.Contains(string(b), "SESSIONS=c1\n") {
		t.Errorf("users/1000 = %q, %v; want SESSIONS=c1", b, err)
	}
	for _, d := range []string{"sessions", "users", "seats"} {
		ents, _ := os.ReadDir(filepath.Join(compatRoot, d))
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), ".") {
				t.Errorf("%s/%s left behind", d, e.Name())
			}
		}
	}
}

// The times and the leader as systemd writes them and sd-login reads
// them: REALTIME= in microseconds (seconds read as January 1970 through
// sd_session_get_start_time), the user's REALTIME= (sd_uid_get_login_time
// answered -EIO without it) from their earliest session, and no LEADER=
// for a session without one (LEADER=0 is -ERANGE, absent -ENODATA).
func TestCompatRecordsTimesAndLeader(t *testing.T) {
	origState, origCompat := stateRoot, compatRoot
	stateRoot, compatRoot = t.TempDir(), t.TempDir()
	t.Cleanup(func() { stateRoot, compatRoot = origState, origCompat })
	for _, d := range []string{"sessions", "users", "seats"} {
		if err := os.MkdirAll(filepath.Join(compatRoot, d), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(stateRoot, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	early := SessionRecord{ID: "c1", UserID: 1000, UserName: "alice", LeaderPID: 4242, Type: "tty",
		Class: "user", RuntimePath: "/run/user/1000", CreatedAt: "2026-11-30T20:00:00Z"}
	late := SessionRecord{ID: "c2", UserID: 1000, UserName: "alice", Type: "tty",
		Class: "user", RuntimePath: "/run/user/1000", CreatedAt: "2026-11-30T21:00:00Z"}
	for _, r := range []SessionRecord{late, early} {
		if err := writeJSONAtomic(filepath.Join(stateRoot, "sessions", r.ID+".json"), r); err != nil {
			t.Fatal(err)
		}
		if err := writeCompatSession(r); err != nil {
			t.Fatal(err)
		}
	}
	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(compatRoot, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	c1, c2, user := read("sessions/c1"), read("sessions/c2"), read("users/1000")
	if !strings.Contains(c1, "\nREALTIME=1796068800000000\n") {
		t.Errorf("c1's REALTIME= is not 2026-11-30T20:00:00Z in microseconds:\n%s", c1)
	}
	if !strings.Contains(c1, "\nLEADER=4242\n") || strings.Contains(c2, "LEADER=") {
		t.Errorf("LEADER= should be written for c1 (4242) and left out for c2 (none):\n%s\n%s", c1, c2)
	}
	if strings.Contains(c1, "MONOTONIC=") {
		t.Errorf("MONOTONIC=0 is still written:\n%s", c1)
	}
	if !strings.Contains(user, "\nREALTIME=1796068800000000\n") {
		t.Errorf("the user's REALTIME= is not their earliest session's:\n%s", user)
	}
}

// The user's REALTIME= is when the user came, not the start of whichever
// session is still open: it stays when the first of two sessions ends, as
// systemd's user_save writes the user's own timestamp, and is the
// Timestamp of the user's object on the bus.
func TestCompatUserRealtimeStays(t *testing.T) {
	origState, origCompat := stateRoot, compatRoot
	stateRoot, compatRoot = t.TempDir(), t.TempDir()
	t.Cleanup(func() { stateRoot, compatRoot = origState, origCompat })
	for _, d := range []string{"sessions", "users", "seats"} {
		if err := os.MkdirAll(filepath.Join(stateRoot, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Came at 20:00 with a session that has ended since.
	if err := writeJSONAtomic(userFile(1000), UserRecord{UID: 1000, Name: "alice",
		RuntimePath: "/run/user/1000", CreatedAt: "2026-11-30T20:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(sessionFile("c2"), SessionRecord{ID: "c2", UserID: 1000, UserName: "alice", Type: "tty",
		Class: "user", RuntimePath: "/run/user/1000", CreatedAt: "2026-11-30T21:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	rewriteCompatAggregates()
	b, err := os.ReadFile(compatUserFile(1000))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\nREALTIME=1796068800000000\n") {
		t.Errorf("the user's REALTIME= moved off the time they came, 1796068800000000:\n%s", b)
	}
}

// ACTIVE_SEATS= names the seats the user is at now, SEATS= those they have
// a session on: somebody switched away from is at none, and an ssh login,
// always active, is on none.
func TestCompatUserActiveSeats(t *testing.T) {
	origState, origCompat, prevVT := stateRoot, compatRoot, currentVT.Load()
	stateRoot, compatRoot = t.TempDir(), t.TempDir()
	t.Cleanup(func() { stateRoot, compatRoot = origState, origCompat; currentVT.Store(prevVT) })
	if err := os.MkdirAll(filepath.Join(stateRoot, "sessions"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, r := range []SessionRecord{
		{ID: "c1", UserID: 1000, SeatID: "seat0", VTNr: 1, Type: "wayland"},
		{ID: "c2", UserID: 1001, SeatID: "seat0", VTNr: 2, Type: "wayland"},
		{ID: "c3", UserID: 1001, Type: "tty", Remote: true},
	} {
		if err := writeJSONAtomic(sessionFile(r.ID), r); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		vt           uint32
		alice, bobby string
	}{{1, "seat0", ""}, {2, "", "seat0"}, {3, "", ""}} {
		currentVT.Store(c.vt)
		rewriteCompatAggregates()
		for uid, want := range map[uint32]string{1000: c.alice, 1001: c.bobby} {
			b, err := os.ReadFile(compatUserFile(uid))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(b), "\nACTIVE_SEATS="+want+"\n") || !strings.Contains(string(b), "\nSEATS=seat0\n") {
				t.Errorf("VT %d, uid %d: want ACTIVE_SEATS=%s and SEATS=seat0 in\n%s", c.vt, uid, want, b)
			}
		}
	}
}
