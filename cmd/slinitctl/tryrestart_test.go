package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// try-restart leaves a stopped service stopped — what a package hook
// needs — where restart would start it; a started one is restarted.
func TestTryRestart(t *testing.T) {
	set, conn := editTestDaemon(t)
	addEditTestService(set, "web", t.TempDir())
	if err := cmdTryRestart(conn, "web", false, false, false); err != nil {
		t.Fatal(err)
	}
	if st := set.FindService("web", false).State(); st != service.StateStopped {
		t.Fatalf("try-restart of a stopped service left it %v", st)
	}

	set.StartService(set.FindService("web", false))
	deadline := time.Now().Add(2 * time.Second)
	for set.FindService("web", false).State() != service.StateStarted && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := cmdTryRestart(conn, "web", false, false, false); err != nil {
		t.Fatal(err)
	}
	if st := set.FindService("web", false).State(); st != service.StateStarted {
		t.Errorf("try-restart of a started service left it %v", st)
	}
}

func TestIsEnabled(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("boot", "type = internal\nwaits-for.d = boot.d\n")
	write("foo", "type = internal\n")
	if got := cmdIsEnabled(dir, "", "foo"); got != 1 {
		t.Errorf("before enable: %d, want 1", got)
	}
	if err := offlineEnable(dir, "", "foo"); err != nil {
		t.Fatal(err)
	}
	if got := cmdIsEnabled(dir, "", "foo"); got != 0 {
		t.Errorf("after enable: %d, want 0", got)
	}
	if got := cmdIsEnabled(dir, "", "absent"); got != 4 {
		t.Errorf("no such service: %d, want 4", got)
	}
}
