package eventloop

import (
	"context"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// The hardware watchdog is fed while Probe is answered: by a loop that
// turns, also while it waits for the pre-shutdown hooks, and not by one
// whose goroutine is held up.
func TestProbeAnswersOnlyWhileTheLoopTurns(t *testing.T) {
	logger := logging.New(logging.LevelError)
	set := service.NewServiceSet(logger)
	set.ServiceActive(nil)
	el := New(set, logger)
	el.sigCh = make(chan os.Signal, 4)
	el.SetEmergencyTimeout(time.Minute)
	hold, release := make(chan struct{}), make(chan struct{})
	el.OnReopenSocket = func() { close(hold); <-release }
	hook, endHook := make(chan struct{}), make(chan struct{})
	el.OnPreShutdown = func(service.ShutdownType) { close(hook); <-endHook }

	if _, running := el.Probe(); running {
		t.Error("a loop that was not started counts as running")
	}
	done := make(chan struct{})
	go func() { el.Run(context.Background()); close(done) }()
	answers := func(when string) {
		t.Helper()
		first, _ := el.Probe()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			if seen, running := el.Probe(); seen > first+1 && running {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("no sign of life from a loop that turns (%s)", when)
			}
		}
	}
	answers("idle")

	el.sigCh <- syscall.SIGUSR1
	<-hold
	first, _ := el.Probe()
	if seen, running := el.Probe(); seen != first || !running {
		t.Errorf("a held-up loop: seen %d then %d, running %v", first, seen, running)
	}
	close(release)
	answers("after the hold")

	el.sigCh <- syscall.SIGINT
	<-hook
	answers("waiting for the pre-shutdown hooks")
	close(endHook)
	el.sigCh <- syscall.SIGINT
	el.sigCh <- syscall.SIGINT
	<-done
	if _, running := el.Probe(); running {
		t.Error("a loop that returned counts as running")
	}
}
