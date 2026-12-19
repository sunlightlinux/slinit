package config

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Random descriptions loaded, reloaded, started, stopped, pinned and
// unloaded: after every step the required-by counts match the edges, no
// edge names a record out of the set, a refused reload has changed no
// edge, and in the end everything stops.
func TestRandomReloadsKeepTheGraph(t *testing.T) {
	seeds := 60
	if testing.Short() {
		seeds = 10
	}
	for seed := range seeds {
		randomReloads(t, int64(seed), 150)
		if t.Failed() {
			t.Fatalf("seed %d", seed)
		}
	}
}

func randomReloads(t *testing.T, seed int64, steps int) {
	rng := rand.New(rand.NewSource(seed))
	dir, ss := newLoaderSet(t)
	defer os.RemoveAll(dir)
	names := []string{"a", "b", "c", "d", "e", "f"}
	for _, n := range names {
		_ = os.Mkdir(filepath.Join(dir, n+".d"), 0o755)
	}
	write := func(n string) {
		var b strings.Builder
		fmt.Fprintf(&b, "type = %s\n", []string{"internal", "internal", "triggered"}[rng.Intn(3)])
		for range rng.Intn(4) {
			fmt.Fprintf(&b, "%s: %s\n", []string{"depends-on", "depends-ms", "waits-for", "wants",
				"prepared-by", "before", "after"}[rng.Intn(7)], names[rng.Intn(len(names))])
		}
		if rng.Intn(4) == 0 {
			fmt.Fprintf(&b, "%s.d: %s.d\n", []string{"depends-on", "waits-for"}[rng.Intn(2)], n)
		}
		if rng.Intn(5) == 0 {
			b.WriteString("manual = yes\n")
		}
		if rng.Intn(5) == 0 {
			b.WriteString("restart = yes\n")
		}
		if rng.Intn(6) == 0 {
			fmt.Fprintf(&b, "%s: %s\n", []string{"part-of", "conflicts"}[rng.Intn(2)], names[rng.Intn(len(names))])
		}
		if rng.Intn(8) == 0 {
			b.WriteString("depends-on: nothere\n")
		}
		writeServiceFile(t, dir, n, b.String())
		l := filepath.Join(dir, n+".d", names[rng.Intn(len(names))])
		if rng.Intn(2) == 0 {
			_ = os.WriteFile(l, nil, 0o644)
		} else {
			_ = os.Remove(l)
		}
	}
	for _, n := range names {
		write(n)
	}
	edges := func(s service.Service) string {
		var out []string
		for _, d := range ownedDeps(s) {
			out = append(out, fmt.Sprintf("%v:%s", d.depType, d.to.Name()))
		}
		// An edge taken back goes to the end of the list.
		slices.Sort(out)
		return fmt.Sprint(out, s.State(), s.Record().RequiredBy())
	}
	var trace []string
	for range steps {
		n := names[rng.Intn(len(names))]
		var s service.Service
		ss.WithGraphLock(func() { s = ss.FindService(n, false) })
		op := rng.Intn(10)
		trace = append(trace, fmt.Sprintf("%s:%d", n, op))
		switch {
		case s == nil:
			write(n)
			ss.WithGraphLock(func() { _, _ = ss.LoadService(n) })
		case op < 3:
			write(n)
			if st := s.State(); st != service.StateStopped && st != service.StateStarted {
				break // the control server refuses it
			}
			before := edges(s)
			if _, err := reloadLocked(ss, s); err != nil && edges(s) != before {
				t.Errorf("refused reload of %s (%v): %s, was %s", n, err, edges(s), before)
			}
		case op < 5:
			ss.StartService(s)
		case op == 5:
			ss.StopService(s)
		case op == 6:
			ss.PinStartService(s)
		case op == 7:
			ss.UnpinService(s)
		case op == 8:
			if ts, ok := s.(*service.TriggeredService); ok {
				ss.SetTriggerService(ts, rng.Intn(3) > 0)
			}
		case op == 9:
			ss.UnloadServiceIfLone(s, nil)
		}
		checkHolds(t, ss)
		for _, s := range ss.ListServices() {
			if s.State() == service.StateStarted && s.Record().RequiredBy() == 0 && !s.Record().IsStartPinned() {
				t.Errorf("%s is STARTED and nothing requires it", s.Name())
			}
		}
		if t.Failed() {
			t.Fatalf("seed %d, after %v", seed, trace)
		}
	}
	for _, s := range ss.ListServices() {
		ss.UnpinService(s)
	}
	for _, s := range ss.ListServices() {
		ss.StopService(s)
	}
	checkHolds(t, ss)
	if n := ss.CountActiveServices(); n != 0 {
		for _, s := range ss.ListServices() {
			t.Logf("%s %v required by %d", s.Name(), s.State(), s.Record().RequiredBy())
		}
		t.Errorf("seed %d: %d services active after every stop; %v", seed, n, trace)
	}
}
