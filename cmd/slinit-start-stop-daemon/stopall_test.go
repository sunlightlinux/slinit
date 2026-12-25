package main

import (
	"syscall"
	"testing"
	"time"
)

// TestStopAllTogether: every process gets its first signal before the
// schedule of any is over.
func TestStopAllTogether(t *testing.T) {
	sh := "/bin/sh"
	// The first ignores TERM, and takes its whole schedule.
	script := `trap "" TERM; echo ready; read x`
	stubborn := startReady(t, sh, "-c", script)
	willing := startReady(t, sh, "-c", "echo ready; read x")

	steps := []Step{{Signal: syscall.SIGTERM, Timeout: 30 * time.Second}}
	done := make(chan []stopResult, 1)
	go func() {
		done <- stopAll([]int{stubborn, willing}, MatchCriteria{Name: "sh", UID: -1}, steps, Options{})
	}()
	w, _ := openTarget(willing)
	defer w.close()
	if !w.waitGone(20 * time.Second) {
		t.Error("the second process still waits for the first one's schedule")
	}
	if err := syscall.Kill(stubborn, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for i, r := range <-done {
		if want := []int{stubborn, willing}[i]; r.pid != want || !r.gone || r.err != nil {
			t.Errorf("result %d: %+v; want pid %d gone", i, r, want)
		}
	}
}
