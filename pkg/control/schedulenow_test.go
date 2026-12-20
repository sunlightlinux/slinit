package control

import (
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// An immediate shutdown asked for through the scheduler returns once the
// system-down hooks have run. A query or a cancel from another client does
// not wait for that.
func TestAnImmediateShutdownDoesNotHoldTheScheduler(t *testing.T) {
	srv := NewServer(nil, "/dev/null", logging.New(logging.LevelError))
	running, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv.ShutdownFunc = func(service.ShutdownType, uint8) {
		close(running)
		<-release // the hooks
	}
	go func() {
		srv.ScheduleShutdown(service.ShutdownReboot, 0, "")
		close(done)
	}()
	<-running
	asked := make(chan bool, 1)
	go func() {
		_, _, ok := srv.ScheduledShutdownInfo()
		asked <- ok || srv.CancelShutdown()
	}()
	select {
	case pending := <-asked:
		if pending {
			t.Error("a shutdown already begun is still reported as scheduled")
		}
	case <-time.After(30 * time.Second):
		t.Error("a query waits for the shutdown's hooks")
	}
	close(release)
	<-done
}
