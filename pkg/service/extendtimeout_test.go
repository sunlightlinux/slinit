package service

import (
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// EXTEND_TIMEOUT_USEC= pushes a running start timeout back to now+N,
// never earlier than it was, and does nothing with no timeout running.
func TestExtendTimeout(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewProcessService(set, "slow")

	set.queueMu.Lock()
	s.armTimer(time.Second, timerStartTimeout)
	before := s.timerDeadline
	set.queueMu.Unlock()

	s.extendTimeout(time.Minute)
	set.queueMu.Lock()
	after, purpose := s.timerDeadline, s.timerPurpose
	set.queueMu.Unlock()
	if purpose != timerStartTimeout || after.Sub(before) < 50*time.Second {
		t.Errorf("deadline moved %v (purpose %v), want about a minute later", after.Sub(before), purpose)
	}

	// Asking for less than is left changes nothing.
	s.extendTimeout(time.Millisecond)
	set.queueMu.Lock()
	if !s.timerDeadline.Equal(after) {
		t.Error("a shorter extension moved the deadline earlier")
	}
	s.cancelTimer()
	set.queueMu.Unlock()

	// No timeout running: nothing is armed.
	s.extendTimeout(time.Minute)
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	if s.processTimer != nil {
		t.Error("an extension armed a timer where none ran")
	}
}

func TestParseExtendTimeout(t *testing.T) {
	m := process.ParseNotifyMessage([]byte("EXTEND_TIMEOUT_USEC=30000000\nSTATUS=migrating"))
	if m.ExtendTimeout != 30*time.Second || m.Status != "migrating" {
		t.Errorf("parsed %v %q", m.ExtendTimeout, m.Status)
	}
	if m := process.ParseNotifyMessage([]byte("EXTEND_TIMEOUT_USEC=-5")); m.ExtendTimeout != 0 {
		t.Errorf("a negative extension parsed as %v", m.ExtendTimeout)
	}
}
