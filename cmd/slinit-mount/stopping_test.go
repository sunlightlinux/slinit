package main

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

type setLogger struct{}

func (setLogger) ServiceStarted(string)      {}
func (setLogger) ServiceStopped(string)      {}
func (setLogger) ServiceFailed(string, bool) {}
func (setLogger) Error(string, ...any)       {}
func (setLogger) Warn(string, ...any)        {}
func (setLogger) Notice(string, ...any)      {}
func (setLogger) Info(string, ...any)        {}
func (setLogger) Debug(string, ...any)       {}

// The question a stop asks changes nothing in slinit: asked with a wake of
// the boot service it started one that was stopped and had a dependent up.
func TestBootServiceDown(t *testing.T) {
	dir, err := os.MkdirTemp("", "smt") // short enough for a socket
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s")
	set := service.NewServiceSet(setLogger{})
	set.SetBootServiceName("boot")
	boot, user := service.NewInternalService(set, "boot"), service.NewInternalService(set, "user")
	set.AddService(boot)
	set.AddService(user)
	user.Record().AddDep(boot, service.DepWaitsFor)
	srv := control.NewServer(set, sock, logging.New(logging.LevelError))
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	ask := func(what string, want bool, state service.ServiceState) {
		t.Helper()
		if got, err := bootServiceDown(sock, 20*time.Second); err != nil || got != want {
			t.Errorf("%s: %v, %v, want %v", what, got, err, want)
		}
		if boot.State() != state {
			t.Errorf("%s: the question left the boot service %v, want %v", what, boot.State(), state)
		}
	}
	set.StartService(boot)
	set.StartService(user)
	ask("up", false, service.StateStarted)
	set.ForceStopService(boot)
	if user.State() != service.StateStarted {
		t.Fatalf("the dependent is %v", user.State())
	}
	ask("stopped by hand", true, service.StateStopped)
	set.StartService(boot)
	ask("up again", false, service.StateStarted)
	set.StopAllServices(service.ShutdownPoweroff)
	ask("shutdown", true, service.StateStopped)
}

// A slinit that takes the connection and says nothing is no "no".
func TestBootServiceDownNoAnswer(t *testing.T) {
	dir, err := os.MkdirTemp("", "smt")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s")
	if _, err := bootServiceDown(sock, time.Second); err == nil {
		t.Error("an answer without a slinit")
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := bootServiceDown(sock, 50*time.Millisecond); err == nil {
		t.Error("an answer from a slinit that gave none")
	}
}
