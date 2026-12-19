package service

import (
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// A process that shuts the listening socket down ends it for every later
// process: the service fails, and opens a new socket when restarted,
// instead of launching a process on the dead one for ever.
func TestOnDemandListenerShutDownFailsTheService(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "od.sock")
	set, _ := newTestSet()
	svc := newOnDemand(t, set, "od-hup", sock, []string{"/bin/sleep", "60"})
	defer stopAndWait(t, set, svc)
	pid := launchOnDemandFor(t, set, svc, sock)

	// As the process would, on its copy of the descriptor; then it ends.
	set.WithGraphLock(func() {
		if err := unix.Shutdown(int(svc.socketFD.Fd()), unix.SHUT_RDWR); err != nil {
			t.Error(err)
		}
	})
	unix.Kill(pid, unix.SIGKILL)

	if got := waitState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
		t.Fatalf("%v with its listener shut down, want STOPPED", got)
	}
	set.WithGraphLock(func() {
		if n := len(svc.demandTriggers); n != 1 {
			t.Errorf("%d processes launched, want the one for the client", n)
		}
		if svc.socketFD != nil {
			t.Error("the dead socket is kept open")
		}
		if svc.stopReason != ReasonFailed {
			t.Errorf("stop reason %v, want a failure", svc.stopReason)
		}
	})

	// A new start has a socket that takes clients again.
	launchOnDemandFor(t, set, svc, sock)
}
