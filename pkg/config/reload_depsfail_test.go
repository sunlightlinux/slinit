package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A hard dependency named by depends-on.d is held to the rule of one named
// in the description: not added to a running service unless it is up.
func TestReloadRefusesStoppedDirDep(t *testing.T) {
	for _, what := range []string{"depends-on", "prepared-by"} {
		dir, ss := newLoaderSet(t)
		writeServiceFile(t, dir, "d", "type = internal\n")
		writeServiceFile(t, dir, "x", "type = internal\n"+what+".d: x.d\n")
		if err := os.Mkdir(filepath.Join(dir, "x.d"), 0o755); err != nil {
			t.Fatal(err)
		}
		x := loadLocked(t, ss, "x")
		ss.StartService(x)
		writeServiceFile(t, dir, filepath.Join("x.d", "d"), "")
		if _, err := reloadLocked(ss, x); err == nil {
			t.Errorf("%s.d: a stopped dependency was added to a running service", what)
		}
		d := ss.FindService("d", false)
		if d.State() != service.StateStopped || len(x.Record().Dependencies()) != 0 {
			t.Errorf("%s.d: after the refusal d is %v, x has %d dependencies", what, d.State(), len(x.Record().Dependencies()))
		}
		ss.StartService(d)
		if _, err := reloadLocked(ss, x); err != nil {
			t.Errorf("%s.d: with d started: %v", what, err)
		}
		checkHolds(t, ss)
		if d.Record().RequiredBy() != 2 {
			t.Errorf("%s.d: d required by %d, want 2", what, d.Record().RequiredBy())
		}
	}
}

// A reload refused for its depth lets go of nothing: a service only this
// one wants goes on running.
func TestRefusedDepthKeepsDependencyUp(t *testing.T) {
	dir, ss := newLoaderSet(t)
	// c0 <- c1 <- ... : x on top of the last is one too deep for t.
	writeServiceFile(t, dir, "c0", "type = internal\n")
	for i := 1; i < MaxDepDepth; i++ {
		writeServiceFile(t, dir, fmt.Sprintf("c%d", i), fmt.Sprintf("type = internal\nafter: c%d\n", i-1))
		loadLocked(t, ss, fmt.Sprintf("c%d", i))
	}
	writeServiceFile(t, dir, "w", "type = internal\n")
	writeServiceFile(t, dir, "x", "type = internal\nwaits-for: w\n")
	writeServiceFile(t, dir, "t", "type = internal\nwaits-for: x\n")
	top := loadLocked(t, ss, "t")
	ss.StartService(top)
	x, w := ss.FindService("x", false), ss.FindService("w", false)
	writeServiceFile(t, dir, "x", fmt.Sprintf("type = internal\nafter: c%d\n", MaxDepDepth-1))
	if _, err := reloadLocked(ss, x); err == nil {
		t.Fatal("the reload was not refused")
	}
	checkHolds(t, ss)
	if w.State() != service.StateStarted || w.Record().RequiredBy() != 1 {
		t.Errorf("w is %v, required by %d; want STARTED, 1", w.State(), w.Record().RequiredBy())
	}
	writeServiceFile(t, dir, "x", "type = internal\n")
	if _, err := reloadLocked(ss, x); err != nil {
		t.Fatal(err)
	}
	if w.State() != service.StateStopped {
		t.Errorf("w is %v once nothing wants it, want STOPPED", w.State())
	}
	checkHolds(t, ss)
}

// A dependency loop closed by an entry of a dependency directory is refused
// at a reload as one closed by the description is. Nothing waits along a
// wants:, so the depth limit does not find this one; its services held
// each other up and could not be stopped.
func TestReloadRefusesLoopThroughDir(t *testing.T) {
	for _, typ := range []string{"internal", "triggered"} {
		dir, ss := newLoaderSet(t)
		if err := os.Mkdir(filepath.Join(dir, "b.d"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeServiceFile(t, dir, "b", "type = internal\ndepends-on.d: b.d\n")
		writeServiceFile(t, dir, "d", "type = internal\nwants: b\n")
		d := loadLocked(t, ss, "d")
		b := ss.FindService("b", false)
		writeServiceFile(t, dir, "b", "type = "+typ+"\ndepends-on.d: b.d\n")
		writeServiceFile(t, dir, filepath.Join("b.d", "d"), "")
		if _, err := reloadLocked(ss, b); err == nil {
			t.Errorf("type %s: the loop was accepted", typ)
		}
		if ss.FindService("b", false) != b || len(b.Record().Dependencies()) != 0 {
			t.Errorf("type %s: the refused reload changed b", typ)
		}
		ss.StartService(d)
		ss.StopService(d)
		if n := ss.CountActiveServices(); n != 0 {
			t.Errorf("type %s: %d services still up after the stop", typ, n)
		}
	}
}
