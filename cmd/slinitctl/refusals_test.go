package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

type nullServiceLog struct{}

func (nullServiceLog) ServiceStarted(string)        {}
func (nullServiceLog) ServiceStopped(string)        {}
func (nullServiceLog) ServiceFailed(string, bool)   {}
func (nullServiceLog) Error(string, ...interface{}) {}
func (nullServiceLog) Info(string, ...interface{})  {}

// A service that refuses `start` says why to `once` as well, and a
// disable that left the link behind fails, on either wire.
func TestRefusalsReachTheClient(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("boot", "type = internal\nwaits-for: child\n")
	write("child", "type = internal\n")
	write("refusing", "type = internal\nrefuse-manual-start = yes\n")
	write("hidden", "type = internal\n")

	ss := service.NewServiceSet(nullServiceLog{})
	ss.SetLoader(config.NewDirLoader(ss, []string{dir}))
	sock := filepath.Join(t.TempDir(), "s")
	srv := control.NewServer(ss, sock, logging.New(logging.LevelError))
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	ss.SetBootServiceName("boot")

	oldQuiet, oldVer := quiet, peerCPVersion
	quiet, peerCPVersion = true, control.CPVersion
	defer func() { quiet, peerCPVersion = oldQuiet, oldVer }()
	conn, err := connectSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	wantErr := func(what string, err error, text string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), text) {
			t.Errorf("%s: %v, want an error with %q", what, err, text)
		}
	}
	wantErr("once", cmdOnce(conn, "refusing"), "refuses manual start")

	// Masked after it was loaded.
	if _, err := loadServiceHandle(conn, "hidden"); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "hidden")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", filepath.Join(dir, "hidden")); err != nil {
		t.Fatal(err)
	}
	wantErr("once", cmdOnce(conn, "hidden"), "masked")
	if st := ss.FindService("hidden", false).State(); st != service.StateStopped {
		t.Errorf("a masked service is %v after once", st)
	}

	// Something no unlink or rmdir removes, in the link's place.
	if err := os.MkdirAll(filepath.Join(dir, "waits-for.d", "child", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := loadServiceHandle(conn, "boot"); err != nil {
		t.Fatal(err)
	}
	wantErr("disable --dinit-compat", cmdDisable(conn, "child", "", true, true), "could not")
	wantErr("disable", cmdDisable(conn, "child", "", false, true), "could not")
}
