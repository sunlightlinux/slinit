package service

import (
	"strings"
	"testing"
)

// A sender that keeps naming refused pids (MAINPID=1, 2, 3 ...) is heard
// out for a burst, then ignored for the rest of the window: each refusal
// walked /proc under queueMu and logged.
func TestMainPIDRefusalsAreBounded(t *testing.T) {
	set, logger := newTestSet()
	s := NewProcessService(set, "m")
	set.AddService(s)
	for pid := 1; pid <= 100; pid++ {
		s.adoptMainPID(pid, 999999, nil) // no launch: every one refused
	}
	logger.mu.Lock()
	n := len(logger.errors)
	last := ""
	if n > 0 {
		last = logger.errors[n-1]
	}
	logger.mu.Unlock()
	if n == 0 || n > mainPIDRefusalBurst {
		t.Errorf("%d error lines for 100 refused MAINPID=, want 1..%d", n, mainPIDRefusalBurst)
	}
	if !strings.Contains(last, "ignoring MAINPID=") {
		t.Errorf("last line %q, want the notice that the rest is ignored", last)
	}
	s.services.queueMu.Lock()
	refused := s.mainPIDRefused
	s.services.queueMu.Unlock()
	if refused != mainPIDRefusalBurst {
		t.Errorf("handled %d refusals, want the burst %d and no more", refused, mainPIDRefusalBurst)
	}
}
