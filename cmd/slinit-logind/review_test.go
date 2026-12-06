package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Review findings on the lid re-check.

// A wake by opening the lid leaves SW_LID 0 queued, unread, while the
// re-check runs: with HoldoffTimeoutSec=0 it must not trust its own
// stale "closed" and suspend the machine again. The switch itself says
// open, and that is what counts.
func TestLidRecheckReadsTheSwitchNotAStaleEvent(t *testing.T) {
	cfg := lidSuspendCfg()
	cfg.HoldoffTimeout = 0
	w, log := watcherWithStub(t, cfg)
	open := false
	w.readLid = func() (closed, ok bool) { return !open, true }

	w.handle(evSW, swLID, 1) // suspends; the machine wakes by the lid opening
	open = true              // ... whose event is still queued
	w.recheckLid()
	if n := strings.Count(calls(t, log), "suspend"); n != 1 {
		t.Errorf("%d suspends: the re-check acted on a lid the switch reports open", n)
	}
	if closed, _ := w.lidState(); closed {
		t.Error("the re-check did not take the switch's state")
	}
}

// countOpens makes the input devices two files in a temporary directory
// and counts how often any of them is opened.
func countOpens(t *testing.T) *atomic.Int32 {
	t.Helper()
	dir := t.TempDir()
	for _, n := range []string{"event0", "event1"} {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var n atomic.Int32
	prevGlob, prevOpen := inputDevGlob, openInput
	inputDevGlob = filepath.Join(dir, "event*")
	openInput = func(p string) (*os.File, error) {
		n.Add(1)
		return prevOpen(p)
	}
	t.Cleanup(func() { inputDevGlob, openInput = prevGlob, prevOpen })
	return &n
}

// A lid shut for hours while docked, or held by a handle-lid-switch
// lock, is re-checked every second: no input node may be opened for it
// (opening one powers the device up).
func TestLidRecheckOpensNoDevices(t *testing.T) {
	root := t.TempDir()
	prev := drmClassDir
	drmClassDir = root
	t.Cleanup(func() { drmClassDir = prev })
	hdmi := filepath.Join(root, "card0-HDMI-A-1")
	_ = os.MkdirAll(hdmi, 0o755)
	_ = os.WriteFile(filepath.Join(hdmi, "enabled"), []byte("enabled\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hdmi, "status"), []byte("connected\n"), 0o644)

	opens := countOpens(t)
	cfg := lidSuspendCfg()
	cfg.HoldoffTimeout = 0
	w, log := watcherWithStub(t, cfg)
	w.readLid = func() (bool, bool) { return true, true }
	w.handle(evSW, swLID, 1) // docked: nothing to do
	opens.Store(0)
	for i := 0; i < 5; i++ {
		w.recheckLid()
	}
	if n := opens.Load(); n != 0 {
		t.Errorf("docked: %d input node opens across 5 re-checks", n)
	}

	_ = os.RemoveAll(hdmi)
	c := addDirect(t, w.m.inhibitors, "handle-lid-switch", "block")
	defer c.Close()
	for i := 0; i < 5; i++ {
		w.recheckLid()
	}
	if n := opens.Load(); n != 0 {
		t.Errorf("handle-lid-switch held: %d input node opens across 5 re-checks", n)
	}
	if got := calls(t, log); got != "" {
		t.Errorf("acted: %q", got)
	}
}

// The dock switch is followed from the watcher's own events.
func TestDockSwitchFollowedFromEvents(t *testing.T) {
	root := t.TempDir()
	prev := drmClassDir
	drmClassDir = root
	t.Cleanup(func() { drmClassDir = prev })
	countOpens(t)
	cfg := lidSuspendCfg()
	cfg.HoldoffTimeout = 0
	w, log := watcherWithStub(t, cfg)
	w.readLid = func() (bool, bool) { return true, true }
	w.handle(evSW, swDOCK, 1)
	w.handle(evSW, swLID, 1)
	if got := calls(t, log); got != "" {
		t.Fatalf("docked by the switch, yet acted: %q", got)
	}
	w.handle(evSW, swDOCK, 0)
	w.recheckLid()
	if got := calls(t, log); !strings.Contains(got, "suspend --no-coordination mem") {
		t.Errorf("undocked by the switch with the lid shut, not suspended: %q", got)
	}
}

// A re-check whose sleep fails says so without --debug, as systemd logs
// the failure whatever is_edge; what holds it back stays quiet.
func TestLidRecheckFailureIsLogged(t *testing.T) {
	cfg := lidSuspendCfg()
	cfg.HoldoffTimeout = 0
	w, _ := watcherWithStub(t, cfg)
	w.readLid = func() (bool, bool) { return true, true }
	stubSlinitctl(t, 1) // the sleep fails
	var lines []string
	prev := logindLogf
	logindLogf = func(format string, a ...any) { lines = append(lines, fmt.Sprintf(format, a...)) }
	t.Cleanup(func() { logindLogf = prev })

	w.noteLidState(true)
	w.recheckLid()
	if !strings.Contains(strings.Join(lines, "\n"), "failed") {
		t.Errorf("a failed re-check sleep was not logged: %q", lines)
	}
	lines = nil
	w.recheckLid() // the same failure again: not repeated
	if len(lines) != 0 {
		t.Errorf("an identical failure was logged again: %q", lines)
	}
	c := addDirect(t, w.m.inhibitors, "handle-lid-switch", "block")
	defer c.Close()
	w.recheckLid()
	if len(lines) != 0 {
		t.Errorf("an inhibited re-check was logged: %q", lines)
	}
}

var _ = time.Second
