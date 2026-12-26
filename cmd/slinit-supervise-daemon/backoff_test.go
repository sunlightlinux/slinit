package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The stepped respawn delay grew with every restart for the life of
// the supervisor, so a daemon that stayed up longer than the respawn
// period between crashes still waited longer each time, up to the cap.
// Each run here outlives the period, so every restart should take the
// first step only.
func TestBackoffResetsAfterStablePeriod(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	runs := filepath.Join(dir, "runs")
	opts := Options{
		Service:          "test",
		PidFile:          filepath.Join(dir, "svc.pid"),
		Exec:             sh,
		Args:             []string{"-c", `echo x >> "$0"; sleep 0.6`, runs},
		Retry:            "TERM/2/KILL/2",
		RespawnPeriod:    400 * time.Millisecond,
		RespawnDelayStep: 300 * time.Millisecond,
		RespawnDelayCap:  10 * time.Second,
	}

	// The steps asked for, not the time they took: a loaded machine adds
	// any amount to that.
	steps := make(chan int, 100)
	orig := respawnDelay
	respawnDelay = func(opts Options, respawn int) time.Duration {
		steps <- respawn
		return orig(opts, respawn)
	}
	done := make(chan int, 1)
	go func() { done <- runSupervisor(opts) }()
	t.Cleanup(func() {
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		select {
		case <-done:
			respawnDelay = orig
		case <-time.After(10 * time.Second):
		}
	})

	for i := 1; i <= 4; i++ {
		select {
		case n := <-steps:
			if n != 1 {
				t.Errorf("restart %d waits %d steps although each run outlived the period", i, n)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("no restart %d in 30 s", i)
		}
	}
}

func TestNextRespawn(t *testing.T) {
	if got := nextRespawn(7, 2*time.Second, time.Second); got != 1 {
		t.Errorf("after a stable run: %d, want 1", got)
	}
	if got := nextRespawn(7, 100*time.Millisecond, time.Second); got != 8 {
		t.Errorf("after a quick crash: %d, want 8", got)
	}
	if got := nextRespawn(3, defaultRespawnPeriod, 0); got != 1 {
		t.Errorf("no period: default %s applies, got %d", defaultRespawnPeriod, got)
	}
	if got := nextRespawn(3, defaultRespawnPeriod-time.Second, 0); got != 4 {
		t.Errorf("no period, up for less than the default %s: %d, want 4", defaultRespawnPeriod, got)
	}
}

// The default window is OpenRC's (120sec since ae3f7ad7a8), and a
// policy whose restarts cannot fit in the window is warned of.
func TestRespawnPeriodDefaultAndWarning(t *testing.T) {
	if defaultRespawnPeriod != 120*time.Second {
		t.Errorf("default respawn period %v, want 2m0s as OpenRC", defaultRespawnPeriod)
	}
	for _, c := range []struct {
		name          string
		max           int
		delay, period time.Duration
		warn          bool
	}{
		{"defaults", defaultRespawnMax, defaultRespawnDelay, defaultRespawnPeriod, false},
		{"fits exactly", 10, 12 * time.Second, 120 * time.Second, false},
		{"does not fit", 10, 13 * time.Second, 120 * time.Second, true},
		{"unlimited", 0, time.Hour, time.Second, false},
		{"no window", 10, time.Hour, 0, false},
	} {
		w := respawnPeriodWarning(Options{RespawnMax: c.max, RespawnDelay: c.delay, RespawnPeriod: c.period})
		if (w != "") != c.warn {
			t.Errorf("%s: warning %q, want one: %v", c.name, w, c.warn)
		}
		if c.warn && !strings.Contains(w, "increase --respawn-period") {
			t.Errorf("%s: %q does not say to increase the period", c.name, w)
		}
	}
}
