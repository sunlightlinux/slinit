package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// A service whose command is `reboot` does not hold up the shutdown it asks
// for: the stop waits for a scripted service's start command and for a
// cron-command, up to a minute, so neither may wait for the stop.
func TestAServiceThatReboots(t *testing.T) {
	// Not in parallel: the server's start sets the umask for a moment.
	for _, kind := range []string{"scripted", "cron"} {
		t.Run(kind, func(t *testing.T) {
			logger := logging.New(logging.LevelError)
			set := service.NewServiceSet(logger)
			sock := filepath.Join(t.TempDir(), "s")
			srv := control.NewServer(set, sock, logger)
			asked := make(chan struct{})
			srv.ShutdownFunc = func(st service.ShutdownType, _ uint8) {
				set.StopAllServices(st)
				close(asked)
			}
			if err := srv.Start(context.Background()); err != nil {
				t.Fatal(err)
			}
			defer srv.Stop()
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			reboot := []string{"/usr/bin/env", "SLINIT_SHUTDOWN_TEST_SOCKET=" + sock,
				"SLINIT_SHUTDOWN_TEST_ARGS=slinit-reboot", self}
			var svc service.Service
			if kind == "scripted" {
				s := service.NewScriptedService(set, "s")
				s.SetStartCommand(reboot)
				svc = s
			} else {
				s := service.NewInternalService(set, "s")
				s.SetCronConfig(reboot, 24*time.Hour, 0, "continue")
				svc = s
			}
			set.AddService(svc)
			set.StartService(svc)
			select {
			case <-asked:
			case <-time.After(30 * time.Second):
				t.Fatal("the command made no request")
			}
			// Well below the minute it takes slinit to give up on them.
			for end := time.Now().Add(30 * time.Second); set.CountActiveServices() > 0; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the stop waits for the service that asked for it")
				}
			}
		})
	}
}
