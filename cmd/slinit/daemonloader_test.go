package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/platform"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// The daemon's loader knows the daemon's cgroup. Nothing is started.
func TestDaemonLoaderKnowsOwnCgroup(t *testing.T) {
	old := cgroupHoldsSelf
	cgroupHoldsSelf = func(p string) bool { return p == "/sys/fs/cgroup/own" }
	t.Cleanup(func() { cgroupHoldsSelf = old })
	dir := t.TempDir()
	for _, n := range []string{"own", "web"} {
		text := "type = process\ncommand = /bin/true\noptions = kill-all-on-stop\ncgroup = /sys/fs/cgroup/" + n + "\n"
		if err := os.WriteFile(filepath.Join(dir, n), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	loader := newDaemonLoader(service.NewServiceSet(logging.New(logging.LevelError)), []string{dir}, platform.None, false)
	if _, err := loader.LoadService("own"); err == nil || !strings.Contains(err.Error(), "slinit itself runs in") {
		t.Errorf("a service in slinit's cgroup: %v", err)
	}
	if _, err := loader.LoadService("web"); err != nil {
		t.Errorf("one beside it: %v", err)
	}
}
