package control

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A cancel that lands as the scheduled timer fires: the timer's callback
// has started but not yet taken scheduledMu. CancelShutdown then finds
// the timer, Stop() cannot stop it any more, and the cancel reports
// success and walls "CANCELLED" - and the callback goes on to shut the
// machine down. The nologin timer already guards against exactly this
// (it checks the deadline it was armed for); the main timer did not.
//
// The test holds scheduledMu across the deadline to stand in for the
// callback being between its start and its Lock.
func TestCancelAtTheDeadlineCancels(t *testing.T) {
	srv := NewServer(nil, "/dev/null", logging.New(logging.LevelError))
	var shutdowns atomic.Int32
	srv.ShutdownFunc = func(service.ShutdownType, uint8) { shutdowns.Add(1) }

	srv.ScheduleShutdown(service.ShutdownReboot, time.Millisecond, "")
	srv.scheduledMu.Lock()
	time.Sleep(50 * time.Millisecond)
	fired := !srv.scheduledTimer.Stop()
	srv.scheduledMu.Unlock()
	if !fired {
		t.Skip("timer had not fired yet")
	}
	cancelled := srv.CancelShutdown()
	time.Sleep(100 * time.Millisecond) // let the callback finish
	if cancelled && shutdowns.Load() != 0 {
		t.Fatalf("CancelShutdown reported the shutdown cancelled, and it ran anyway")
	}
}
