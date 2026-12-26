package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// run --unit starts the command it was given, or fails: under the name of
// another service that one was started, with exit status 0.
func TestRunUnitNameTaken(t *testing.T) {
	root := t.TempDir()
	rundir, etc, out := filepath.Join(root, "slinit.d"), filepath.Join(root, "etc"), filepath.Join(root, "out")
	t.Setenv("XDG_RUNTIME_DIR", root)
	for _, d := range []string{rundir, etc} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"loaded", "file"} {
		if err := os.WriteFile(filepath.Join(etc, n), []byte("type = internal\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	logger := logging.New(logging.LevelError)
	set := service.NewServiceSet(logger)
	set.SetLoader(config.NewDirLoader(set, []string{rundir, etc}))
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
	run := func(unit, word string) error {
		return cmdRun(conn, []string{"--unit", unit, "--type=scripted", "--wait", "--", "/bin/sh", "-c", "echo " + word + " >> " + out})
	}
	wrote := func() string { b, _ := os.ReadFile(out); return strings.Join(strings.Fields(string(b)), " ") }

	if _, err := loadServiceHandle(conn, "loaded"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"loaded", "file"} {
		if err := run(n, "never"); err == nil || !strings.Contains(err.Error(), "exists") {
			t.Errorf("--unit %s: %v", n, err)
		}
		if _, err := os.Lstat(filepath.Join(rundir, n)); err == nil {
			t.Errorf("--unit %s hides the service of that name", n)
		}
	}
	if err := run("job", "one"); err != nil {
		t.Fatal(err)
	}
	if err := run("job", "never"); err == nil || !strings.Contains(err.Error(), "STARTED") {
		t.Errorf("over one that is started: %v", err)
	}
	if err := cmdStop(conn, "job", false, false, false, false); err != nil {
		t.Fatal(err)
	}
	if err := run("job", "two"); err != nil {
		t.Errorf("over one that has stopped: %v", err)
	}
	for end := time.Now().Add(10 * time.Second); wrote() != "one two" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	if got := wrote(); got != "one two" {
		t.Errorf("ran %q, want one two", got)
	}

	// One that waits for its timer has not run.
	if err := cmdRun(conn, []string{"--unit", "cal", "--on-calendar", "2099-01-01", "--", "/bin/true"}); err != nil {
		t.Fatal(err)
	}
	if err := run("cal", "never"); err == nil || !strings.Contains(err.Error(), "timer") {
		t.Errorf("over one with a timer: %v", err)
	}
	if err := unloadService(conn, "cal", unloadPatience); err != nil {
		t.Fatal(err)
	}
	if err := run("cal", "three"); err != nil {
		t.Errorf("over one that was unloaded: %v", err)
	}

	// Nor has one that waits for its path.
	if err := cmdRun(conn, []string{"--unit", "path", "--path-property", "PathExists=" + filepath.Join(root, "nothing"), "--", "/bin/true"}); err != nil {
		t.Fatal(err)
	}
	if err := run("path", "never"); err == nil || !strings.Contains(err.Error(), "a path that is to start it") || set.FindService("path", false) == nil {
		t.Errorf("over one with a path: %v", err)
	}

	// The refusal of an instance leaves nothing loaded behind.
	for n, body := range map[string]string{
		"tmpl": "type = internal\ndepends-on = dep1\nwaits-for = loaded\n",
		"dep1": "type = internal\ndepends-on = dep2\nafter = dep3\n", "dep2": "type = internal\n", "dep3": "type = internal\n",
	} {
		if err := os.WriteFile(filepath.Join(etc, n), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := run("tmpl@x", "never"); err == nil || !strings.Contains(err.Error(), "exists") {
		t.Errorf("--unit tmpl@x: %v", err)
	}
	for _, n := range []string{"tmpl@x", "dep1", "dep2", "dep3"} {
		if set.FindService(n, false) != nil {
			t.Errorf("%s is still loaded", n)
		}
	}
	if set.FindService("loaded", false) == nil {
		t.Error("a service that was loaded before is not any more")
	}
}
