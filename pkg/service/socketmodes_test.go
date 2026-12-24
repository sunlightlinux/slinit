package service

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

// fileMode is the permission bits of the file at path.
func fileMode(t *testing.T, path string) uint32 {
	t.Helper()
	return uint32(lstatT(t, path).Mode) & 0o7777
}

// Each listener's file gets the mode at its place, and its directory the
// one there.
func TestSocketModePerListener(t *testing.T) {
	old := unix.Umask(0o022)
	defer unix.Umask(old)
	d := t.TempDir()
	at := func(p string) string { return filepath.Join(d, p) }
	gid := os.Getegid()
	s, _ := openWithOpts(t, SocketOptions{
		Modes:          []uint32{0o666, 0o600, 0o640, 0, 0o777}, // 0: as the umask makes it
		UIDs:           []int{-1, os.Geteuid(), -1, -1, -1},
		GIDs:           []int{gid, -1, gid, -1, -1},
		DirectoryModes: []uint32{0o755, 0o700, 0o711, 0o755, 0o755},
	}, at("a/s"), "unixgram:"+at("b/s"), "fifo:"+at("c/p"), "unixpacket:"+at("a/z"), "tcp:127.0.0.1:0")
	for p, want := range map[string]uint32{"a": 0o755, "b": 0o700, "c": 0o711, "a/s": 0o666, "b/s": 0o600, "c/p": 0o640, "a/z": 0o755} {
		if got := fileMode(t, at(p)); got != want {
			t.Errorf("%s has mode %04o, want %04o", p, got, want)
		}
	}
	if n := len(s.listenFDs()); n != 5 {
		t.Errorf("%d descriptors, want 5", n)
	}
}

// From its first moment a listener's file is open to nobody the service's
// mode does not name, whatever slinit's umask.
func TestSocketNeverWiderThanItsMode(t *testing.T) {
	old := unix.Umask(0)
	defer unix.Umask(old)
	defer func() { testHookAfterBind = nil }()
	for _, pre := range []string{"", "unixgram:", "unixpacket:", "fifo:"} {
		p := filepath.Join(t.TempDir(), "s")
		seen := false
		testHookAfterBind = func() {
			seen = true
			if m := fileMode(t, p); m&^0o600 != 0 {
				t.Errorf("%s%s is made with mode %04o", pre, p, m)
			}
		}
		openWithOpts(t, SocketOptions{Modes: []uint32{0o620}}, pre+p)
		if !seen {
			t.Errorf("%s: the hook did not run", pre)
		}
		if m := fileMode(t, p); m != 0o620 {
			t.Errorf("%s%s has mode %04o, want 0620", pre, p, m)
		}
	}
}

// The mode's group bits come after the group they are for, and the user
// after the mode, which slinit sets as the owner.
func TestSocketAttrsOrder(t *testing.T) {
	var got []string
	a := listenerAttrs{mode: 0o660, modeSet: true, uid: 5, gid: 6}
	err := a.set(func(m uint32) error {
		got = append(got, "mode")
		return nil
	}, func(uid, gid int) error {
		switch {
		case uid == -1 && gid == 6:
			got = append(got, "group")
		case uid == 5 && gid == -1:
			got = append(got, "user")
		default:
			t.Errorf("chown to %d:%d", uid, gid)
		}
		return nil
	})
	if want := []string{"group", "mode", "user"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("set %v (%v), want %v", got, err, want)
	}
}

// An open socket keeps its mode over a reload. One that is opened again
// gets the mode its path has by then, wherever in the list that is, and its
// old one when the path is no longer listed.
func TestSocketModeAfterReload(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
	s, _ := openWithOpts(t, SocketOptions{Modes: []uint32{0o666, 0o600}}, a, b)
	reopen := func() {
		t.Helper()
		for _, fd := range s.listenFDs() {
			if err := unix.Shutdown(fd, unix.SHUT_RDWR); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.openSocket(); err != nil {
			t.Fatal(err)
		}
	}
	s.Record().SetSocketPaths([]string{b, a})
	s.Record().SetSocketOptions(SocketOptions{Modes: []uint32{0o640, 0o660}})
	if fileMode(t, a) != 0o666 || fileMode(t, b) != 0o600 {
		t.Errorf("a reload changed an open socket: %04o %04o", fileMode(t, a), fileMode(t, b))
	}
	reopen()
	if fileMode(t, a) != 0o660 || fileMode(t, b) != 0o640 {
		t.Errorf("opened again with %04o %04o, want 0660 0640", fileMode(t, a), fileMode(t, b))
	}
	s.Record().SetSocketPaths([]string{a})
	s.Record().SetSocketOptions(SocketOptions{Modes: []uint32{0o666}})
	reopen()
	if fileMode(t, a) != 0o666 || fileMode(t, b) != 0o640 {
		t.Errorf("opened again with %04o %04o, want 0666 0640", fileMode(t, a), fileMode(t, b))
	}
}
