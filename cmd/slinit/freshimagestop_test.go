package main

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// A process the kill sweep could not end (stuck on a dead NFS mount)
// that has slinit's standard output keeps the catch-all logger's pipe
// open. The stop of that logger before the exec of the fresh image
// waited for the pipe's end without a bound: the shutdown stood there,
// a power-off or a halt for good.
func TestStopCatchAllForExecDoesNotWaitForAHeldPipe(t *testing.T) {
	cal, err := logging.StartCatchAll(filepath.Join(t.TempDir(), "catch-all.log"))
	if err != nil {
		t.Fatalf("StartCatchAll: %v", err)
	}
	// What such a process holds: a copy of fd 1, the pipe's write end.
	held, err := syscall.Dup(1)
	if err != nil {
		cal.Stop()
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		stopCatchAllForExec(cal)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Error("still waiting for the pipe's end after 10s")
	}
	// Let the stop left behind finish.
	syscall.Close(held)
	cal.Stop()
}
