package util

import (
	"os"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDup2(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	target, err := unix.FcntlInt(r.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(target)

	if err := Dup2(int(w.Fd()), target); err != nil {
		t.Fatal(err)
	}
	if _, err := unix.Write(target, []byte("x")); err != nil {
		t.Errorf("the target is not the pipe's write end: %v", err)
	}
	if fl, err := unix.FcntlInt(uintptr(target), unix.F_GETFD, 0); err != nil || fl&unix.FD_CLOEXEC != 0 {
		t.Errorf("flags %#x, %v: a descriptor from dup2 is inherited", fl, err)
	}

	// dup3 alone refuses the same descriptor twice.
	before, _ := unix.FcntlInt(w.Fd(), unix.F_GETFD, 0)
	if err := Dup2(int(w.Fd()), int(w.Fd())); err != nil {
		t.Errorf("same descriptor: %v", err)
	}
	if after, _ := unix.FcntlInt(w.Fd(), unix.F_GETFD, 0); after != before {
		t.Errorf("same descriptor: flags went from %#x to %#x", before, after)
	}
	const closed = 1 << 20
	if err := Dup2(closed, closed); err != unix.EBADF {
		t.Errorf("same closed descriptor: %v, want EBADF", err)
	}
}
