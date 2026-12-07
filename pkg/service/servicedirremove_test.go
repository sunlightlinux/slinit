package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// A runtime directory removed at stop, and any service directory
// slinitctl clean removes, went through os.RemoveAll(path): a symlink a
// run-as user left in its own /run/foo (runtime-directory = foo
// foo/a/b, link foo/a -> /etc) had PID 1 delete /etc/b. Both go through
// process.RemoveServiceDir now, which follows no symlink below the base.
func TestServiceDirRemovalFollowsNoSymlink(t *testing.T) {
	for _, how := range []string{"stop", "clean"} {
		root := t.TempDir()
		base, victim := filepath.Join(root, "run"), filepath.Join(root, "etc")
		if err := os.MkdirAll(filepath.Join(base, "foo"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(victim, "b"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(victim, filepath.Join(base, "foo", "a")); err != nil {
			t.Fatal(err)
		}
		set, _ := newTestSet()
		svc := NewProcessService(set, "linked")
		svc.Record().SetServiceDirs([]process.ServiceDir{
			{Path: filepath.Join(base, "foo", "a", "b"), Base: base, Volatile: true, Kind: "runtime"},
		}, 0)
		if how == "stop" {
			svc.Record().cleanupServiceDirs(false)
		} else {
			_, _ = set.CleanService(svc, map[string]bool{"runtime": true}, false)
		}
		if _, err := os.Stat(filepath.Join(victim, "b")); err != nil {
			t.Errorf("%s: the symlink's target was removed: %v", how, err)
		}
	}
}
