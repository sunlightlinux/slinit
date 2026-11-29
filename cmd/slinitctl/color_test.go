package main

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Off the terminal nothing changes; on it the state is wrapped and reset.
func TestPaint(t *testing.T) {
	prev := useColor
	t.Cleanup(func() { useColor = prev })
	useColor = false
	if got := paint(stateColor(service.StateStarted), "STARTED"); got != "STARTED" {
		t.Errorf("colour off: %q", got)
	}
	useColor = true
	if got := paint(stateColor(service.StateStarted), "STARTED"); got != colorGreen+"STARTED"+colorReset {
		t.Errorf("colour on: %q", got)
	}
	if got := paint(stateColor(service.StateStopped), "STOPPED"); got != "STOPPED" {
		t.Errorf("stopped is not coloured: %q", got)
	}
}
