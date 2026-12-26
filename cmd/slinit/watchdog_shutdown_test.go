package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
	"github.com/sunlightlinux/slinit/pkg/shutdown"
	"github.com/sunlightlinux/slinit/pkg/watchdog"
)

// Which shutdowns the watchdog is left armed for. The fake device refuses
// every ioctl, so a handover shows as its warning, and as the magic close.
func TestWatchdogForShutdownTimeouts(t *testing.T) {
	origReboot, origKexec := rebootWatchdogTimeout, kexecWatchdogTimeout
	t.Cleanup(func() {
		rebootWatchdogTimeout, kexecWatchdogTimeout = origReboot, origKexec
		shutdown.HoldWatchdog(nil)
	})
	if origReboot != 10*time.Minute || origKexec != 0 {
		t.Errorf("defaults %s and %s, want 10m and none", origReboot, origKexec)
	}
	for _, c := range []struct {
		st            service.ShutdownType
		reboot, kexec time.Duration
		container     bool
		handover      string
	}{
		{service.ShutdownReboot, 2 * time.Minute, 0, false, "--reboot-watchdog-timeout"},
		{service.ShutdownReboot, 2 * time.Minute, 0, true, ""},
		{service.ShutdownReboot, 0, time.Minute, false, ""},
		{service.ShutdownKexec, 2 * time.Minute, 0, false, ""},
		{service.ShutdownKexec, 0, time.Minute, false, "--kexec-watchdog-timeout"},
		{service.ShutdownPoweroff, time.Minute, time.Minute, false, ""},
		{service.ShutdownHalt, time.Minute, time.Minute, false, ""},
		{service.ShutdownSoftReboot, time.Minute, time.Minute, false, ""},
	} {
		rebootWatchdogTimeout, kexecWatchdogTimeout = c.reboot, c.kexec
		dev := t.TempDir() + "/wd"
		if err := os.WriteFile(dev, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		wd := watchdog.NewLate(watchdog.Config{Device: dev}, watchdog.LateHooks{
			Waiting:     func(error) {},
			Armed:       func(*watchdog.Feeder) {},
			Unavailable: func(err error) { t.Fatalf("not armed: %v", err) },
		})
		wd.Start(false)
		var log bytes.Buffer
		logger := logging.New(logging.LevelDebug)
		logger.SetOutput(&log)
		watchdogForShutdown(wd, c.st, c.container, logger)
		if got := strings.Contains(log.String(), "disarmed for the shutdown"); got != (c.handover != "") || !strings.Contains(log.String(), c.handover) {
			t.Errorf("%+v: log %q", c, log.String())
		}
	}
}
