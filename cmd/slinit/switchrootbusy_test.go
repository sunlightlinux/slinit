package main

import (
	"io"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/eventloop"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestSwitchRootBusy(t *testing.T) {
	logger := logging.New(logging.LevelError)
	logger.SetOutput(io.Discard)
	loopIn := func(st service.ShutdownType) *eventloop.EventLoop {
		loop := eventloop.New(service.NewServiceSet(nil), logger)
		if st != service.ShutdownNone {
			loop.InitiateShutdown(st)
		}
		return loop
	}
	for _, tc := range []struct {
		name   string
		active bool
		st     service.ShutdownType
		want   string // in the refusal, "" for none
	}{
		{"idle", false, service.ShutdownNone, ""},
		{"after a remain", false, service.ShutdownRemain, ""},
		{"second switch", true, service.ShutdownNone, "already in progress"},
		{"reboot under way", false, service.ShutdownReboot, "a shutdown (reboot) is under way"},
		{"soft reboot under way", false, service.ShutdownSoftReboot, "a shutdown (softreboot) is under way"},
	} {
		err := switchRootBusy(tc.active, loopIn(tc.st))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
	}
}
