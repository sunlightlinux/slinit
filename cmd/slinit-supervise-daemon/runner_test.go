package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// slinit-runner needs root's privileges to narrow the bounding set and to
// enter a chroot, so it changes the user itself.
func TestRunnerChangesTheUserItself(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "args")
	script := "#!/bin/sh\nfor a; do printf '%s ' \"$a\"; done > " + out + "\n"
	if err := os.WriteFile(filepath.Join(dir, "slinit-runner"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	_, exited, err := startDaemon(Options{Exec: "/bin/true", User: "12345", Group: "23456",
		ChDir: "/usr", Capabilities: "cap_net_bind_service"})
	if err != nil {
		t.Fatalf("startDaemon: %v", err)
	}
	<-exited
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--run-as-uid=12345", "--run-as-gid=23456", "--supp-gid=23456", "--chdir=/usr", "--ambient-cap=10"} {
		if !strings.Contains(" "+string(b), " "+want+" ") {
			t.Errorf("no %s in %s", want, b)
		}
	}
}
