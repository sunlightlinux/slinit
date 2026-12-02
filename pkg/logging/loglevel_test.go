package logging

import (
	"io"
	"testing"
	"time"
)

// The control socket sets the level while services log from their own
// goroutines; -race catches a plain field here.
func TestSetLevelWhileLogging(t *testing.T) {
	l := New(LevelInfo)
	l.SetOutput(io.Discard)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 2000; i++ {
			l.Info("x %d", i)
		}
	}()
	for i := 0; i < 2000; i++ {
		l.SetLevel(Level(i % 5))
	}
	<-done
}

func TestParseLevel(t *testing.T) {
	for in, want := range map[string]Level{"debug": LevelDebug, "INFO": LevelInfo, "notice": LevelNotice,
		"warn": LevelWarn, "warning": LevelWarn, "error": LevelError, "err": LevelError} {
		if got, ok := ParseLevel(in); !ok || got != want {
			t.Errorf("ParseLevel(%q) = %v %v, want %v", in, got, ok, want)
		}
	}
	if _, ok := ParseLevel("loud"); ok {
		t.Error("ParseLevel accepted an unknown name")
	}
	for l := LevelDebug; l <= LevelError; l++ {
		if got, _ := ParseLevel(l.Name()); got != l {
			t.Errorf("%v does not round-trip through Name", l)
		}
	}
}

// After a zone change PID 1 kept stamping its log in the zone it started
// with; SetZone moves the timestamps.
func TestSetZoneMovesTimestamps(t *testing.T) {
	t.Cleanup(func() { logZone.Store(nil) })
	at := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	SetZone(time.FixedZone("X+3", 3*3600))
	if got := formatTimestamp(at); got != "13:00:00" {
		t.Errorf("got %q, want 13:00:00", got)
	}
	SetZone(nil) // a step: the zone stays
	if got := formatTimestamp(at); got != "13:00:00" {
		t.Errorf("after SetZone(nil): %q", got)
	}
}
