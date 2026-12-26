package main

import (
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// run -r keeps a process service started once its command has ended, as
// systemd-run -r does; it was refused.
func TestRunRemainAfterExit(t *testing.T) {
	root := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", root)
	logger := logging.New(logging.LevelError)
	set := service.NewServiceSet(logger)
	set.SetLoader(config.NewDirLoader(set, []string{filepath.Join(root, "slinit.d")}))
	sock := filepath.Join(root, "s")
	srv := control.NewServer(set, sock, logger)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop() })
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	defer func(q bool) { quiet = q }(quiet)
	quiet = true

	if err := cmdRun(conn, []string{"-r", "--unit", "job", "--", "/bin/true"}); err != nil {
		t.Fatal(err)
	}
	svc := set.FindService("job", false)
	if svc == nil || !svc.Record().RemainAfterExit() {
		t.Fatalf("job = %v, want it with remain-after-exit", svc)
	}
	for end := time.Now().Add(20 * time.Second); svc.PID() > 0 || svc.State() != service.StateStarted; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("pid %d, state %v; want none, STARTED", svc.PID(), svc.State())
		}
	}
	if err := cmdStop(conn, "job", false, false, false, false); err != nil {
		t.Fatal(err)
	}
}
