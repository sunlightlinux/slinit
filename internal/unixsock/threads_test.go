package unixsock

import (
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not: %s", what)
		}
	}
}

func TestThreadsLimit(t *testing.T) {
	pool := threads{max: 3}
	var now, most, done atomic.Int32
	hold := make(chan struct{})
	for range 20 {
		pool.run(func() {
			if n := now.Add(1); n > most.Load() {
				most.Store(n)
			}
			<-hold
			now.Add(-1)
			done.Add(1)
		})
	}
	eventually(t, "three run", func() bool { return now.Load() == 3 })
	close(hold)
	eventually(t, "all are done", func() bool { return done.Load() == 20 && pool.idle() })
	if most.Load() != 3 {
		t.Errorf("%d at once, want 3", most.Load())
	}
}

// All closers of the process together keep to one limit.
func TestFDClosersShareTheThreads(t *testing.T) {
	var now, most atomic.Int32
	hold := make(chan struct{})
	closers := make([]FDCloser, 2*receivedCloses.max/maxCloseThreads)
	for i := range closers {
		for range maxCloseThreads {
			closers[i].run(-1, func() {
				if n := now.Add(1); n > most.Load() {
					most.Store(n)
				}
				<-hold
				now.Add(-1)
			})
		}
	}
	eventually(t, "the threads are taken", func() bool { return now.Load() == int32(receivedCloses.max) })
	close(hold)
	eventually(t, "all are done", receivedCloses.idle)
	if int(most.Load()) != receivedCloses.max {
		t.Errorf("%d at once, want %d", most.Load(), receivedCloses.max)
	}
}

func TestSameSocket(t *testing.T) {
	a, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	dup, err := unix.FcntlInt(uintptr(a[0]), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		t.Fatal(err)
	}
	null, err := unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, fd := range []int{a[0], a[1], dup, null} {
			unix.Close(fd)
		}
	}()
	if !sameSocket(a[0], dup) {
		t.Error("a duplicate is not the same socket")
	}
	if sameSocket(a[0], a[1]) || sameSocket(null, dup) || sameSocket(null, null) || sameSocket(-1, dup) {
		t.Error("another file is the same socket")
	}
}
