package ebpf

import (
	"testing"

	"golang.org/x/sys/unix"
)

// A load a signal interrupted is made again; one that never gets through,
// or that failed for another reason, ends in its error.
func TestLoadInterruptedIsRetried(t *testing.T) {
	calls := 0
	fd, err := retryAgain(func() (int, error) {
		if calls++; calls < 4 {
			return -1, unix.EAGAIN
		}
		return 7, nil
	})
	if fd != 7 || err != nil || calls != 4 {
		t.Errorf("fd %d, %v after %d calls; want 7 after 4", fd, err, calls)
	}
	for _, e := range []error{unix.EAGAIN, unix.EPERM} {
		calls = 0
		if _, err := retryAgain(func() (int, error) { calls++; return -1, e }); err != e {
			t.Errorf("error %v, want %v", err, e)
		}
		if e == unix.EPERM && calls != 1 {
			t.Errorf("EPERM: %d calls", calls)
		}
	}
}
