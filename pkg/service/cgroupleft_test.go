package service

import (
	"os"
	"slices"
	"syscall"
	"testing"
	"time"
)

// busyCgroup is a cgroup whose removal is refused while it is populated, as
// the kernel's is, and the removals that were not.
func busyCgroup(t *testing.T) (path string, populated func(bool), removed func() []string) {
	t.Helper()
	path, populated = fakeCgroup(t)
	populated(true)
	var gone []string // under queueMu, like every removal
	remove := func(p string) error {
		if on, _ := readCgroupPopulated(p); on {
			return syscall.EBUSY
		}
		gone = append(gone, p)
		return os.RemoveAll(p)
	}
	oldPlain, oldTree := removeCgroupFunc, removeCgroupTreeFunc
	removeCgroupFunc, removeCgroupTreeFunc = remove, remove
	t.Cleanup(func() { removeCgroupFunc, removeCgroupTreeFunc = oldPlain, oldTree })
	return path, populated, func() []string { return slices.Clone(gone) }
}

// stoppedIn runs a service in cg and stops it, with another cgroup set by a
// reload meanwhile.
func stoppedIn(t *testing.T, set *ServiceSet, cg string, delegate bool) *ScriptedService {
	t.Helper()
	s := NewScriptedService(set, "s")
	s.SetStartCommand([]string{"/bin/true"})
	set.AddService(s)
	set.StartService(s)
	mustReachState(t, s, StateStarted)
	runsIn(s.Record(), cg)
	set.queueMu.Lock()
	s.Record().SetDelegate(delegate, nil)
	s.Record().SetCgroupPath("")
	set.queueMu.Unlock()
	set.StopService(s)
	mustReachState(t, s, StateStopped)
	return s
}

func lookEnded(set *ServiceSet, rec *ServiceRecord) func() bool {
	return func() bool {
		set.queueMu.Lock()
		defer set.queueMu.Unlock()
		return rec.cgroupLook == nil
	}
}

// A process the stop killed may still be exiting when the service stops: its
// cgroup is removed once it has. It stayed for good.
func TestCgroupLeftBusyIsRemovedOnceEmpty(t *testing.T) {
	for _, delegate := range []bool{false, true} {
		set, _ := newTestSet()
		cg, populated, removed := busyCgroup(t)
		rec := stoppedIn(t, set, cg, delegate).Record()
		set.queueMu.Lock()
		before := removed()
		set.queueMu.Unlock()
		if len(before) != 0 {
			t.Fatalf("removed %v with a process in it", before)
		}
		populated(false)
		waitUntil(t, "the end of the looks", lookEnded(set, rec))
		set.queueMu.Lock()
		if got := removed(); !slices.Equal(got, []string{cg}) || rec.cgroupLeft != "" {
			t.Errorf("delegate %v: removed %v, want %s; still noted as left: %q", delegate, got, cg, rec.cgroupLeft)
		}
		set.queueMu.Unlock()
	}
}

// It is let be when it is no longer what the run left: in use by a new run
// or another service, or made again, with limits that may be an
// administrator's. Nor is it looked at for ever.
func TestCgroupLeftBusyIsLetBe(t *testing.T) {
	for _, tc := range []struct {
		name    string
		happens func(set *ServiceSet, rec *ServiceRecord, l *cgroupLook)
	}{
		{"new run", func(_ *ServiceSet, rec *ServiceRecord, l *cgroupLook) {
			rec.SetCgroupPath(l.path)
			rec.state.Store(StateStarting)
			rec.enterCgroup()
		}},
		{"another service", func(set *ServiceSet, _ *ServiceRecord, l *cgroupLook) {
			other := NewProcessService(set, "other")
			other.Record().SetCgroupPath(l.path)
			set.AddService(other)
		}},
		{"made again", func(_ *ServiceSet, _ *ServiceRecord, l *cgroupLook) {
			if err := os.Rename(l.path, l.path+".old"); err != nil {
				t.Error(err)
			}
			if err := os.Mkdir(l.path, 0o755); err != nil {
				t.Error(err)
			}
		}},
		{"too late", func(_ *ServiceSet, _ *ServiceRecord, l *cgroupLook) { l.end = time.Time{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, _ := newTestSet()
			cg, populated, removed := busyCgroup(t)
			rec := stoppedIn(t, set, cg, false).Record()
			set.queueMu.Lock()
			l := rec.cgroupLook
			set.queueMu.Unlock()
			if l == nil {
				t.Fatal("nothing looks at the cgroup again")
			}
			if tc.name != "another service" { // AddService locks
				set.queueMu.Lock()
				tc.happens(set, rec, l)
				set.queueMu.Unlock()
			} else {
				tc.happens(set, rec, l)
			}
			if tc.name == "another service" || tc.name == "new run" {
				populated(false)
			}
			waitUntil(t, "the end of the looks", lookEnded(set, rec))
			set.queueMu.Lock()
			defer set.queueMu.Unlock()
			if got := removed(); len(got) != 0 {
				t.Errorf("removed %v", got)
			}
			rec.runCgroup.Store(nil)
			rec.state.Store(StateStopped)
		})
	}
}

// A service that failed before it ran in its cgroup does not wait for what
// is there.
func TestCgroupNeverRunInIsNotWaitedFor(t *testing.T) {
	set, _ := newTestSet()
	cg, _, _ := busyCgroup(t)
	rec := NewInternalService(set, "s").Record()
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	rec.SetCgroupPath(cg)
	rec.removeOwnCgroup()
	if rec.cgroupLook != nil {
		t.Error("waits for a cgroup it never ran in")
	}
}

// A start on its way to the cgroup keeps it, as pre-start commands may have
// prepared it, but when it is given up before the run the look goes on. It
// ended, and the cgroup stayed.
func TestCgroupLeftOutlastsAnAbandonedStart(t *testing.T) {
	set, _ := newTestSet()
	cg, populated, removed := busyCgroup(t)
	rec := stoppedIn(t, set, cg, false).Record()
	set.queueMu.Lock()
	l := rec.cgroupLook
	rec.SetCgroupPath(cg)
	rec.state.Store(StateStarting)
	set.queueMu.Unlock()
	if l == nil {
		t.Fatal("nothing looks at the cgroup again")
	}
	populated(false)
	ended := rec.lookStep(l)
	set.queueMu.Lock()
	if got := removed(); ended || len(got) != 0 {
		t.Errorf("during the start: ended %v, removed %v", ended, got)
	}
	rec.state.Store(StateStopped)
	set.queueMu.Unlock()
	waitUntil(t, "the end of the looks", lookEnded(set, rec))
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	if got := removed(); !slices.Equal(got, []string{cg}) {
		t.Errorf("removed %v, want %s", got, cg)
	}
}

// The time of the look does not run out while such a start waits, however long
// that is; it did, and the cgroup stayed.
func TestCgroupLeftOutlastsALongStart(t *testing.T) {
	set, _ := newTestSet()
	cg, populated, removed := busyCgroup(t)
	rec := stoppedIn(t, set, cg, false).Record()
	set.queueMu.Lock()
	l := rec.cgroupLook
	rec.SetCgroupPath(cg)
	rec.state.Store(StateStarting)
	if l != nil {
		l.end = time.Time{} // it has waited for that long
	}
	set.queueMu.Unlock()
	if l == nil {
		t.Fatal("nothing looks at the cgroup again")
	}
	if rec.lookStep(l) {
		t.Error("the look ended during the start")
	}
	set.queueMu.Lock()
	rec.state.Store(StateStopped) // given up
	set.queueMu.Unlock()
	populated(false)
	waitUntil(t, "the end of the looks", lookEnded(set, rec))
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	if got := removed(); !slices.Equal(got, []string{cg}) {
		t.Errorf("removed %v, want %s", got, cg)
	}
}
