package main

import (
	"errors"
	"os"
	"path/filepath"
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

// TestRetryZeroRemovesThePidfile: with --retry 0, as in OpenRC, though the
// process may still be there.
func TestRetryZeroRemovesThePidfile(t *testing.T) {
	for _, tc := range []struct {
		opts Options
		gone bool
	}{
		{Options{Retry: "0"}, true},
		{Options{Retry: "0", SignalOnly: true}, false},
		{Options{OKnodo: true}, false},
		{Options{Retry: "0", OKnodo: true}, false},
	} {
		pid := startReady(t, "/bin/sh", "-c", `trap "" TERM; echo ready; read x`)
		pidfile := filepath.Join(t.TempDir(), "pid")
		if err := writePIDFile(pidfile, pid); err != nil {
			t.Fatal(err)
		}
		tc.opts.PidFile, tc.opts.Signal, tc.opts.Quiet = pidfile, syscall.SIGTERM, true
		if code := cmdStop(tc.opts); code != exitOK {
			t.Errorf("exit %d", code)
		}
		if _, err := os.Stat(pidfile); errors.Is(err, os.ErrNotExist) != tc.gone {
			t.Errorf("--retry %q, signal only %v, oknodo %v: pidfile gone is not %v (%v)", tc.opts.Retry, tc.opts.SignalOnly, tc.opts.OKnodo, tc.gone, err)
		}
	}
}
