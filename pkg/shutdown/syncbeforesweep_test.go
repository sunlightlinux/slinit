package shutdown

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// What is dirty is written out before the processes are killed, by a
// child, unless --no-sync, in a container, or in a program that cannot be
// that child (slinit-shutdown --system).
func TestExecuteSyncsBeforeTheSweep(t *testing.T) {
	origAllowed, origSync, origCont := freshImageAllowed.Load(), syncEnabled, inContainerFunc
	origGetpid := getpidFunc
	t.Cleanup(func() {
		freshImageAllowed.Store(origAllowed)
		syncEnabled, inContainerFunc, getpidFunc = origSync, origCont, origGetpid
	})
	getpidFunc = func() int { return 1 }
	for _, c := range []struct {
		name                 string
		slinit, sync, inCont bool
		want                 bool
	}{
		{"a machine", true, true, false, true},
		{"no-sync", true, false, false, false},
		{"a container", true, true, true, false},
		{"another program", false, true, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "synced")
			t.Setenv("SLINIT_TEST_SYNC_MARKER", marker)
			standInChild(t, "helper")
			freshImageAllowed.Store(c.slinit)
			syncEnabled, inContainerFunc = c.sync, func() bool { return c.inCont }
			var synced []bool
			runExecuteWithMocksHook(t, func() {
				killFunc = func(int, syscall.Signal) error {
					_, err := os.Stat(marker)
					synced = append(synced, err == nil)
					return syscall.ESRCH
				}
			})
			if len(synced) == 0 {
				t.Fatal("no sweep")
			}
			if synced[0] != c.want {
				t.Errorf("synced before SIGTERM: %v, want %v", synced[0], c.want)
			}
		})
	}
}
