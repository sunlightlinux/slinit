package shutdown

import (
	"sync/atomic"
	"syscall"
	"testing"
)

// What is dirty is written out before the processes are killed, unless
// --no-sync or in a container.
func TestExecuteSyncsBeforeTheSweep(t *testing.T) {
	origSync, origCont, origGetpid := syncEnabled, inContainerFunc, getpidFunc
	t.Cleanup(func() {
		syncEnabled, inContainerFunc, getpidFunc = origSync, origCont, origGetpid
	})
	getpidFunc = func() int { return 1 }
	for _, c := range []struct {
		name         string
		sync, inCont bool
		want         bool
	}{
		{"a machine", true, false, true},
		{"no-sync", false, false, false},
		{"a container", true, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			syncEnabled, inContainerFunc = c.sync, func() bool { return c.inCont }
			var syncs atomic.Int32
			var synced []bool
			runExecuteWithMocksHook(t, func() {
				syncFunc = func() { syncs.Add(1) }
				killFunc = func(int, syscall.Signal) error {
					synced = append(synced, syncs.Load() > 0)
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
