package unixsock

import (
	"io"
	"os"
	"runtime"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
)

// The pauses before a system call that closes descriptors is nudged, each
// twice the one before, for as long as it lasts.
const (
	nudgeFirst = 5 * time.Millisecond
	nudgeMax   = time.Second
)

// nudged calls f, which closes descriptors, and sends its thread a signal
// now and then while it lasts. SIGURG is what the Go runtime interrupts its
// own threads with: it has a handler, always, which does nothing here.
func nudged(f func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pid, tid := os.Getpid(), unix.Gettid()
	var (
		mu    sync.Mutex
		ended bool
		timer *time.Timer
		pause = nudgeFirst
	)
	mu.Lock()
	timer = crashguard.AfterFunc("unixsock.nudged", pause, func() {
		mu.Lock()
		defer mu.Unlock()
		if ended { // the thread may be another's by now
			return
		}
		_ = unix.Tgkill(pid, tid, unix.SIGURG)
		pause = min(2*pause, nudgeMax)
		timer.Reset(pause)
	})
	mu.Unlock()
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		ended = true
		timer.Stop()
	}()
	f()
}

// CloseWithin closes a unix socket that others may have sent descriptors
// to: with it go the messages nobody read, and what they carry. first, if
// not nil, is called before, to wait for whoever still uses the socket. It
// waits d at most, and reports whether all is done; what is not goes on.
func CloseWithin(c io.Closer, first func(), d time.Duration) bool {
	done := make(chan struct{})
	closeApart(c, first, func() { close(done) })
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// closeApart closes c in the background, after first, and calls ended.
func closeApart(c io.Closer, first, ended func()) {
	closing := func() {
		nudged(func() { c.Close() })
		ended()
	}
	if first == nil {
		socketCloses.run(closing)
		return
	}
	crashguard.Go("unixsock.closeApart", func() {
		first()
		socketCloses.run(closing)
	})
}
