package service

import (
	"net"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// An on-demand service whose sockets could not be watched again when its
// process ended, or whose watch failed later, stayed STARTED with nobody
// to launch the process for its clients.
func TestOnDemandListensAgainAfterShortage(t *testing.T) {
	swapVar(t, &demandRetryDelay, 10*time.Millisecond)
	const failures = 4 // of one service
	for _, name := range []string{"arm", "poll"} {
		t.Run(name, func(t *testing.T) {
			var armed, polled, failed atomic.Int32
			swapVar(t, &demandPipe2, func(p []int, flags int) error {
				// The first arms the start.
				if n := armed.Add(1); name == "arm" && n > 1 && n <= 1+failures {
					failed.Add(1)
					return syscall.EMFILE
				}
				return unix.Pipe2(p, flags)
			})
			swapVar(t, &demandPoll, func(fds []unix.PollFd) error {
				if n := polled.Add(1); name == "poll" && n > 1 && n <= 1+failures {
					failed.Add(1)
					return syscall.ENOMEM
				}
				return pollParked(fds)
			})
			sock := filepath.Join(t.TempDir(), "s")
			log := &recordingLogger{}
			set := NewServiceSet(log)
			svc := newOnDemand(t, set, "od", sock, []string{"/bin/sleep", "1000"})
			defer stopAndWait(t, set, svc)
			set.StartService(svc)
			if st := waitState(t, svc, StateStarted, 20*time.Second); st != StateStarted {
				t.Fatalf("state = %v, want STARTED", st)
			}
			c, err := net.Dial("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			waitUntil(t, "the first launch", func() bool { return svc.PID() > 0 })
			first := svc.PID()
			if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			// The client was not accepted: still in the backlog, it
			// launches the process again once the sockets are watched.
			waitUntil(t, "the shortage", func() bool { return failed.Load() > 0 })
			end := time.Now().Add(20 * time.Second)
			for p := svc.PID(); p == 0 || p == first; p = svc.PID() {
				if time.Now().After(end) {
					t.Fatalf("no process for the waiting client after %d failures; state %v", failed.Load(), svc.State())
				}
				time.Sleep(5 * time.Millisecond)
			}
			if n := log.count("cannot re-arm"); n != 1 {
				t.Errorf("the reason was logged %d times, want once", n)
			}
		})
	}
}
