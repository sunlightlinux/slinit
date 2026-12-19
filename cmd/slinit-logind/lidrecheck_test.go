package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The lid is level-triggered, as in systemd-logind (logind-button.c's
// button_recheck): while it stays closed the action is checked again,
// so a close that came inside the holdoff window, while a lock was held
// or while docked is acted on once that no longer holds. Before, only
// the closing event counted, and a laptop closed during the 30 s after
// start-up or resume stayed awake with its lid shut.

func lidSuspendCfg() buttonConfig {
	cfg := defaultButtonConfig()
	cfg.LidSwitch = actionSuspend
	cfg.LidSwitchExternalPower = actionSuspend
	cfg.HoldoffTimeout = time.Hour
	return cfg
}

// endHoldoff is the holdoff window running out.
func endHoldoff(w *buttonWatcher) {
	w.mu.Lock()
	w.holdoffUntil = time.Now().Add(-time.Second)
	w.mu.Unlock()
}

func TestLidClosedInHoldoffActsWhenHoldoffEnds(t *testing.T) {
	w, log := watcherWithStub(t, lidSuspendCfg())
	w.armHoldoff()

	w.handle(evSW, swLID, 1)
	w.recheckLid()
	if got := calls(t, log); got != "" {
		t.Fatalf("acted inside the holdoff: %q", got)
	}
	endHoldoff(w)
	w.recheckLid()
	if got := calls(t, log); !strings.Contains(got, "suspend --no-coordination mem") {
		t.Errorf("lid still closed after the holdoff, not suspended; invocations %q", got)
	}
}

// After the resume the holdoff is armed again: the re-check does not
// put the machine straight back to sleep.
func TestLidRecheckWaitsOutHoldoffAfterResume(t *testing.T) {
	cfg := lidSuspendCfg()
	w, log := watcherWithStub(t, cfg)
	w.handle(evSW, swLID, 1) // suspends, and "wakes"
	if n := strings.Count(calls(t, log), "suspend"); n != 1 {
		t.Fatalf("%d suspends on the close, want 1", n)
	}
	w.recheckLid()
	if n := strings.Count(calls(t, log), "suspend"); n != 1 {
		t.Errorf("re-check right after the resume suspended again (%d suspends)", n)
	}
}

// A sleep asked over D-Bus re-arms the holdoff too, as systemd arms it
// for every action it runs: the lid re-check must not undo a resume.
func TestBusSleepArmsLidHoldoff(t *testing.T) {
	cfg := lidSuspendCfg()
	w, _ := watcherWithStub(t, cfg)
	w.m.lidWatcher.Store(w)
	if w.inHoldoff() {
		t.Fatal("setup: in holdoff")
	}
	if err := w.m.doAction(actionSuspend); err != nil {
		t.Fatal(err)
	}
	if !w.inHoldoff() {
		t.Error("no holdoff after a sleep not started by the watcher")
	}
}

// The lid read closed when the devices were opened, at start-up: acted
// on once the holdoff is over.
func TestLidClosedAtStartupActsAfterHoldoff(t *testing.T) {
	w, log := watcherWithStub(t, lidSuspendCfg())
	w.armHoldoff()
	w.noteLidState(true)
	w.recheckLid()
	if got := calls(t, log); got != "" {
		t.Fatalf("acted inside the start-up holdoff: %q", got)
	}
	endHoldoff(w)
	w.recheckLid()
	if got := calls(t, log); !strings.Contains(got, "suspend --no-coordination mem") {
		t.Errorf("lid closed since start-up, not suspended; invocations %q", got)
	}
}

func TestLidOpenStopsRecheck(t *testing.T) {
	w, log := watcherWithStub(t, lidSuspendCfg())
	w.armHoldoff()
	w.handle(evSW, swLID, 1)
	w.handle(evSW, swLID, 0)
	endHoldoff(w)
	w.recheckLid()
	if got := calls(t, log); got != "" {
		t.Errorf("acted on a lid that is open: %q", got)
	}
}

// Undocking with the lid shut: HandleLidSwitchDocked= no longer applies,
// HandleLidSwitch= does.
func TestLidRecheckFollowsUndock(t *testing.T) {
	root := t.TempDir()
	prev := drmClassDir
	drmClassDir = root
	t.Cleanup(func() { drmClassDir = prev })
	hdmi := filepath.Join(root, "card0-HDMI-A-1")
	if err := os.MkdirAll(hdmi, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(hdmi, "enabled"), []byte("enabled\n"), 0o644)
	_ = os.WriteFile(filepath.Join(hdmi, "status"), []byte("connected\n"), 0o644)

	cfg := lidSuspendCfg()
	cfg.HoldoffTimeout = 0
	w, log := watcherWithStub(t, cfg)
	w.handle(evSW, swLID, 1)
	w.recheckLid()
	if got := calls(t, log); got != "" {
		t.Fatalf("docked (external display) but acted: %q", got)
	}
	if err := os.RemoveAll(hdmi); err != nil {
		t.Fatal(err)
	}
	w.recheckLid()
	if got := calls(t, log); !strings.Contains(got, "suspend --no-coordination mem") {
		t.Errorf("undocked with the lid shut, not suspended; invocations %q", got)
	}
}

// A handle-lid-switch lock held back the close; once it goes, the
// re-check acts.
func TestLidRecheckAfterLockReleased(t *testing.T) {
	cfg := lidSuspendCfg()
	cfg.HoldoffTimeout = 0
	w, log := watcherWithStub(t, cfg)
	client := addDirect(t, w.m.inhibitors, "handle-lid-switch", "block")
	w.handle(evSW, swLID, 1)
	w.recheckLid()
	if got := calls(t, log); got != "" {
		t.Fatalf("acted through a handle-lid-switch lock: %q", got)
	}
	client.Close()
	waitUntil(t, 2*time.Second, "the lock to go", func() bool { return len(w.m.inhibitors.list()) == 0 })
	w.recheckLid()
	if got := calls(t, log); !strings.Contains(got, "suspend --no-coordination mem") {
		t.Errorf("lock released with the lid shut, not suspended; invocations %q", got)
	}
}

// lock and secure-attention-key act on the event only (logind-action.c:
// "if (!is_edge) return 0"): a re-check must not repeat them.
func TestLidRecheckDoesNotRepeatEdgeOnlyActions(t *testing.T) {
	n := 0
	sakHook = func(string) { n++ }
	t.Cleanup(func() { sakHook = nil })
	cfg := defaultButtonConfig()
	cfg.LidSwitch = actionSecureAttentionKey
	cfg.LidSwitchExternalPower = actionSecureAttentionKey
	cfg.HoldoffTimeout = 0
	onSeat0(t)
	w, _ := watcherWithStub(t, cfg)
	w.seat = "seat0"
	w.handle(evSW, swLID, 1)
	if n != 1 {
		t.Fatalf("the close emitted %d SecureAttentionKey, want 1", n)
	}
	w.recheckLid()
	w.recheckLid()
	if n != 1 {
		t.Errorf("re-checks repeated an edge-only action: %d emissions", n)
	}
}

// A lid set to hibernate on a machine that can only suspend, whose
// suspend fails too: the note that it suspends instead, like the failure
// itself, is said once and not after every holdoff.
func TestLidRecheckFallbackNoteNotRepeated(t *testing.T) {
	cfg := lidSuspendCfg()
	cfg.LidSwitch = actionHibernate
	cfg.LidSwitchExternalPower = actionHibernate
	cfg.HoldoffTimeout = 0
	w, _ := watcherWithStub(t, cfg)
	w.readLid = func() (bool, bool) { return true, true }
	sleepProbe(t, "mem")
	stubSlinitctl(t, 1) // the sleep fails
	var lines []string
	prev := logindLogf
	logindLogf = func(format string, a ...any) { lines = append(lines, fmt.Sprintf(format, a...)) }
	t.Cleanup(func() { logindLogf = prev })

	w.noteLidState(true)
	w.recheckLid()
	first := strings.Join(lines, "\n")
	if !strings.Contains(first, "suspending instead") || !strings.Contains(first, "failed") {
		t.Fatalf("the first attempt said %q, want the note and the failure", first)
	}
	lines = nil
	w.recheckLid()
	if len(lines) != 0 {
		t.Errorf("an identical failed re-check logged again: %q", lines)
	}
}
