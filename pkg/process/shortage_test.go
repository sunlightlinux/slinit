package process

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestIsShortage(t *testing.T) {
	for _, e := range []error{syscall.EMFILE, syscall.ENFILE, syscall.ENOMEM, syscall.ENOBUFS} {
		if !IsShortage(fmt.Errorf("x: %w", &os.PathError{Op: "open", Path: "/x", Err: e})) {
			t.Errorf("IsShortage(%v) = false", e)
		}
	}
	for _, e := range []error{nil, syscall.ENOENT, syscall.EACCES, errors.New("x")} {
		if IsShortage(e) {
			t.Errorf("IsShortage(%v) = true", e)
		}
	}
}

// openat2 short of a descriptor says nothing about symlinks: opening the
// file the other way, one having come free meanwhile, had it count as
// reached through one, and the pid in it refused.
func TestReadPIDFileInfoShortage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pid")
	if err := os.WriteFile(path, fmt.Appendln(nil, os.Getpid()), 0o644); err != nil {
		t.Fatal(err)
	}
	defer func() { openat2 = unix.Openat2 }()
	openat2 = func(int, string, *unix.OpenHow) (int, error) { return -1, unix.EMFILE }
	if _, res, _, err := ReadPIDFileInfo(path); res != PIDResultFailed || !IsShortage(err) {
		t.Errorf("result %v, error %v; want a failure that is a shortage", res, err)
	}
}
