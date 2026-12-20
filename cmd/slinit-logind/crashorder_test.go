package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// deletions runs f and returns the files it removed from dirs, in order.
func deletions(t *testing.T, f func(), dirs ...string) []string {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Skipf("no inotify: %v", err)
	}
	defer unix.Close(fd)
	for _, d := range dirs {
		if _, err := unix.InotifyAddWatch(fd, d, unix.IN_DELETE); err != nil {
			t.Fatal(err)
		}
	}
	f()
	var out []string
	buf := make([]byte, 64<<10)
	for {
		n, err := unix.Read(fd, buf)
		if err != nil || n <= 0 {
			return out
		}
		for b := buf[:n]; len(b) >= unix.SizeofInotifyEvent; {
			ev := (*unix.InotifyEvent)(unsafe.Pointer(&b[0]))
			end := unix.SizeofInotifyEvent + int(ev.Len)
			out = append(out, strings.TrimRight(string(b[unix.SizeofInotifyEvent:end]), "\x00"))
			b = b[end:]
		}
	}
}

// The daemon's own record of a session or user goes last: it is what the
// next daemon finishes an interrupted removal by. The other way round, one
// killed in between left /run/systemd/sessions/<id> behind for good, and
// polkitd, which reads it, a session that was still active.
func TestOwnRecordRemovedLast(t *testing.T) {
	m := usersBus(t)
	compatRoot0 := compatRoot
	compatRoot = t.TempDir()
	t.Cleanup(func() { compatRoot = compatRoot0 })
	for _, d := range []string{filepath.Join(stateRoot, "users"), filepath.Join(compatRoot, "sessions"), filepath.Join(compatRoot, "users")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rec := SessionRecord{ID: "c2", UserID: 4711, UserName: "nosuchuser"}
	if err := writeJSONAtomic(sessionFile("c2"), rec); err != nil {
		t.Fatal(err)
	}
	if err := writeJSONAtomic(userFile(4711), UserRecord{UID: 4711, Name: "nosuchuser"}); err != nil {
		t.Fatal(err)
	}
	if err := writeCompatSession(rec); err != nil {
		t.Fatal(err)
	}
	got := deletions(t, func() {
		if derr := m.releaseSession("c2"); derr != nil {
			t.Fatal(derr)
		}
	}, filepath.Join(stateRoot, "sessions"), filepath.Join(compatRoot, "sessions"))
	if want := []string{"c2", "c2.json"}; !slices.Equal(got, want) {
		t.Errorf("removed %v, want %v", got, want)
	}
	got = deletions(t, func() {
		sessionMu.Lock()
		defer sessionMu.Unlock()
		m.dropUserLocked(4711)
	}, filepath.Join(stateRoot, "users"), filepath.Join(compatRoot, "users"))
	if want := []string{"4711", "4711.json"}; !slices.Equal(got, want) {
		t.Errorf("removed %v, want %v", got, want)
	}
}
