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

// A shutdown started by a signal does its pre-shutdown work on the loop's
// goroutine, the only one that reads signals. While a system-down hook
// hung, the operator's second and third Ctrl+Alt+Del were not looked at.
func TestRepeatedSignalsCutAHungPreShutdownShort(t *testing.T) {
	logger := logging.New(logging.LevelError)
	set := service.NewServiceSet(logger)
	set.ServiceActive(nil) // never stops
	el := New(set, logger)
	el.sigCh = make(chan os.Signal, 4)
	el.SetEmergencyTimeout(time.Minute)
	entered, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	el.OnPreShutdown = func(service.ShutdownType) { close(entered); <-release }

	done := make(chan struct{})
	go func() { el.Run(context.Background()); close(done) }()
	el.sigCh <- syscall.SIGINT
	<-entered
	el.sigCh <- syscall.SIGINT
	el.sigCh <- syscall.SIGINT
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the third signal did not force the shutdown: the loop is still waiting for the hook")
	}
	if !set.IsShuttingDown() {
		t.Error("the services were not asked to stop")
	}
}
