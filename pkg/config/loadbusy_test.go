package config

import (
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Loads, reloads and unloads made while others start and stop, as the
// control server makes them: a load is made under the graph lock
// (WithGraphLock), so it does not race with a propagation walking the same
// edges. Under -race; the holds have to add up at the end.
func TestLoadWhileServicesStartAndStop(t *testing.T) {
	dir, ss := newLoaderSet(t)
	writeServiceFile(t, dir, "base", "type = internal\n")
	writeServiceFile(t, dir, "mid", "type = internal\ndepends-on: base\n")
	writeServiceFile(t, dir, "top", "type = internal\nwaits-for: mid\npart-of: base\n")
	base, mid, top := loadLocked(t, ss, "base"), loadLocked(t, ss, "mid"), loadLocked(t, ss, "top")

	stop := make(chan struct{})
	var churn, work sync.WaitGroup
	for _, s := range []service.Service{base, mid, top} {
		churn.Add(1)
		go func() {
			defer churn.Done()
			for {
				select {
				case <-stop:
					return
				default:
					ss.StartService(s)
					ss.StopService(s)
				}
			}
		}()
	}
	for g := range 3 {
		work.Add(1)
		go func() {
			defer work.Done()
			for i := range 150 {
				n := fmt.Sprintf("n%d-%d", g, i)
				def := "type = internal\ndepends-on: base\nwaits-for: mid\nbefore: top\nconflicts: " + n + "x\n"
				if err := os.WriteFile(dir+"/"+n, []byte(def), 0o644); err != nil {
					t.Error(err)
					return
				}
				var s service.Service
				var err error
				ss.WithGraphLock(func() { s, err = ss.LoadService(n) })
				if err != nil {
					t.Error(err)
					return
				}
				ss.StartService(s)
				if err := os.WriteFile(dir+"/"+n, []byte("type = internal\nwaits-for: base\nafter: mid\n"), 0o644); err != nil {
					t.Error(err)
					return
				}
				_, _ = reloadLocked(ss, s)
				ss.StopService(s)
				ss.UnloadServiceIfLone(s, nil)
			}
		}()
	}
	work.Wait()
	close(stop)
	churn.Wait()
	for _, s := range []service.Service{base, mid, top} {
		ss.StopService(s)
	}
	checkHolds(t, ss)
	if n := ss.CountActiveServices(); n != 0 {
		t.Errorf("%d services active after every stop", n)
	}
	if n := len(ss.ListServices()); n != 3 {
		t.Errorf("%d services loaded, want 3", n)
	}
}

// A service loaded, run and unloaded under a new name each time, as
// slinitctl run --collect does, leaves nothing behind.
func TestTransientRunsLeaveNothing(t *testing.T) {
	dir, ss := newLoaderSet(t)
	once := func(i int) {
		n := fmt.Sprintf("run-%d", i)
		writeServiceFile(t, dir, n, "type = scripted\ncommand = /bin/true\nlog-type = buffer\n")
		s := loadLocked(t, ss, n)
		ss.StartService(s)
		waitFor(t, n, func() bool { return s.State() == service.StateStarted })
		ss.StopService(s)
		waitFor(t, n+" to stop", func() bool { return s.State() == service.StateStopped })
		ss.UnloadService(s)
		os.Remove(dir + "/" + n)
	}
	fds := func() int {
		e, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skip(err)
		}
		return len(e)
	}
	for i := range 5 {
		once(i)
	}
	g, f := runtime.NumGoroutine(), fds()
	for i := 5; i < 105; i++ {
		once(i)
	}
	waitFor(t, "goroutines and descriptors to settle", func() bool {
		runtime.GC()
		return runtime.NumGoroutine() <= g+5 && fds() <= f+5
	})
	if n := len(ss.GetLoader().(*DirLoader).systemdLoaded); n != 0 {
		t.Errorf("the loader remembers %d unloaded names", n)
	}
}
