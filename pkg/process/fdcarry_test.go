package process

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func cloexec(t *testing.T, fd int) bool {
	t.Helper()
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
	if err != nil {
		t.Fatalf("fd %d: %v", fd, err)
	}
	return flags&unix.FD_CLOEXEC != 0
}

// What is left for the next image is open over an execve, and the image
// that takes it makes it its own again: the same files under their names,
// closed on the exec of a service.
func TestCarryFDs(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	c, err := CarryFDs(map[string][]FDStoreEntry{"web": {{Name: "a", File: r}, {Name: "b", File: w, NoPoll: true}}})
	if err != nil || c == nil || len(c.fds) != 2 {
		t.Fatalf("CarryFDs = %v, %v", c, err)
	}
	fd := c.List()
	flags := func(when string, want bool) {
		t.Helper()
		for _, n := range append([]int{fd}, c.fds...) {
			if cloexec(t, n) != want {
				t.Errorf("%s: descriptor %d is close-on-exec: %v", when, n, !want)
			}
		}
	}
	flags("made", true) // no child gets them
	if err := c.Inherit(true); err != nil {
		t.Fatal(err)
	}
	flags("for the exec", false)
	if err := c.Inherit(false); err != nil {
		t.Fatal(err)
	}
	flags("after a failed exec", true)
	if err := c.Inherit(true); err != nil {
		t.Fatal(err)
	}
	w.Close() // as the exec does

	stores, err := TakeCarriedFDs(fd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0); err == nil {
		t.Error("the list is still open")
	}
	got := stores["web"]
	if len(stores) != 1 || len(got) != 2 || got[0].Name != "a" || got[1].Name != "b" || got[0].NoPoll || !got[1].NoPoll {
		t.Fatalf("stores = %v", stores)
	}
	for _, e := range got {
		if !cloexec(t, int(e.File.Fd())) {
			t.Errorf("%s would reach every child", e.Name)
		}
	}
	if _, err := got[1].File.WriteString("x"); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1)
	if _, err := r.Read(b); err != nil || b[0] != 'x' {
		t.Errorf("read %q, %v", b, err)
	}
	got[0].File.Close()
	got[1].File.Close()
	// Nothing is left of the copies either: the pipe is at its end.
	if n, err := r.Read(b); n != 0 || err == nil {
		t.Errorf("a copy of the write end is still open (%d, %v)", n, err)
	}
}

func TestCarryFDsNothing(t *testing.T) {
	c, err := CarryFDs(nil)
	if c != nil || err != nil {
		t.Errorf("CarryFDs(nil) = %v, %v", c, err)
	}
	c.Close()
}

// The number may come from a command line: anything but the list stays
// as it is.
func TestTakeCarriedFDsRefuses(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	open, err := unix.MemfdCreate("x", unix.MFD_ALLOW_SEALING)
	if err != nil {
		t.Skip(err)
	}
	defer unix.Close(open)
	for _, fd := range []int{int(f.Fd()), open, 1 << 20} {
		if s, err := TakeCarriedFDs(fd); err == nil || s != nil {
			t.Errorf("fd %d: %v, %v", fd, s, err)
		}
	}
	if _, err := f.Stat(); err != nil {
		t.Errorf("a file that is no list was closed: %v", err)
	}
	// A list with numbers that are not to be taken.
	list, err := carryList([]carriedFD{{"s", "std", 1, false}, {"s", "gone", 1 << 20, false}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := TakeCarriedFDs(list)
	if len(s) != 0 || err == nil || !strings.Contains(err.Error(), "bad number 1") || !strings.Contains(err.Error(), `"gone"`) {
		t.Errorf("%v, %v", s, err)
	}
	if cloexec(t, 1) {
		t.Error("stdout was made close-on-exec")
	}
}
