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

func TestSuspendBusy(t *testing.T) {
	logger := logging.New(logging.LevelError)
	logger.SetOutput(io.Discard)
	if err := suspendBusy(nil); err != nil {
		t.Errorf("before the event loop: refused: %v", err)
	}
	for _, st := range []service.ShutdownType{service.ShutdownNone, service.ShutdownRemain, service.ShutdownPoweroff} {
		loop := eventloop.New(service.NewServiceSet(nil), logger)
		if st != service.ShutdownNone {
			loop.InitiateShutdown(st)
		}
		if err := suspendBusy(loop); (err != nil) != (st != service.ShutdownNone) {
			t.Errorf("shutdown %v: got %v", st, err)
		}
	}
}

func TestScheduleRefused(t *testing.T) {
	logger := logging.New(logging.LevelError)
	logger.SetOutput(io.Discard)
	if err := scheduleRefused(nil); err != nil {
		t.Errorf("before the event loop: refused: %v", err)
	}
	for st, want := range map[service.ShutdownType]bool{
		service.ShutdownNone: false, service.ShutdownRemain: false, service.ShutdownSoftReboot: true,
	} {
		loop := eventloop.New(service.NewServiceSet(nil), logger)
		if st != service.ShutdownNone {
			loop.InitiateShutdown(st)
		}
		if err := scheduleRefused(loop); (err != nil) != want {
			t.Errorf("shutdown %v: got %v", st, err)
		}
	}
}
