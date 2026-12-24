package service

import (
	"fmt"
	"math/rand"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// The index answers as a look at every service does, whatever has changed
// between two questions: settings, runs, the daemon's own cgroups, services
// coming, going and replaced.
func TestCgroupIndexAgreesWithTheScan(t *testing.T) {
	rnd := rand.New(rand.NewSource(3))
	paths := []string{"", "/c", "/c/a", "/c/a/", "/c/ab", "/c/a/b", "/c/a/b/x", "/c/x.slice/s1", "rel", "rel/x", "/", "."}
	slicesOf := []string{"", "", "x.slice", "a"}
	yes, no := 0, 0
	for g := range 300 {
		set := NewServiceSet(&testLogger{})
		set.SetSliceRoot("/c")
		n := 0
		add := func(name string) Service {
			var s Service
			if rnd.Intn(4) == 0 {
				s = NewInternalService(set, name)
			} else {
				s = NewScriptedService(set, name)
			}
			s.Record().SetCgroupPath(paths[rnd.Intn(len(paths))])
			s.Record().SetSlice(slicesOf[rnd.Intn(len(slicesOf))])
			return s
		}
		for step := range 60 {
			all := set.ListServices()
			var s Service
			if len(all) > 0 {
				s = all[rnd.Intn(len(all))]
			}
			switch op := rnd.Intn(12); {
			case s == nil || op == 0 && len(all) < 8:
				set.AddService(add(fmt.Sprintf("s%d", n)))
				n++
			case op == 1:
				set.RemoveService(s)
			case op == 2:
				set.ReplaceService(s, add(s.Name()))
			case op == 3:
				set.AddService(add(s.Name())) // over the one there
			case op <= 5:
				s.Record().SetCgroupPath(paths[rnd.Intn(len(paths))])
			case op == 6:
				s.Record().SetSlice(slicesOf[rnd.Intn(len(slicesOf))])
			case op <= 8:
				s.Record().enterCgroup()
			case op == 9:
				s.Record().state.Store(StateStarted)
				s.Record().Stopped()
			case op == 10 && rnd.Intn(4) == 0:
				set.SetDefaultCgroupPath(paths[rnd.Intn(len(paths))])
			case op == 11:
				set.SetSliceRoot([]string{"", "/c", "/c/a"}[rnd.Intn(3)])
			}
			all = set.ListServices()
			if len(all) == 0 {
				continue
			}
			self := all[rnd.Intn(len(all))]
			dir := filepath.Clean(paths[rnd.Intn(len(paths))])
			if rnd.Intn(3) == 0 {
				dir = filepath.Join(dir, ".control")
				self.Record().SetDelegate(rnd.Intn(2) == 0, nil)
			}
			claimed, spawns := map[Service][]string{}, map[*ServiceRecord]bool{}
			for _, s := range all {
				if s == self {
					continue
				}
				for _, p := range s.Record().CgroupPaths() {
					if cgroupCovers(dir, p) {
						claimed[s] = append(claimed[s], filepath.Clean(p))
					}
				}
				if s.Type() == TypeScripted && slices.Contains(s.Record().spawnCgroups(), dir) {
					spawns[s.Record()] = true
				}
			}
			svc, p := set.CgroupClaimedBy(dir, self.Name())
			if (svc != nil) != (len(claimed) > 0) || svc != nil && !slices.Contains(claimed[svc], p) {
				t.Fatalf("graph %d, step %d: %s claimed by %v at %q, the scan says %v", g, step, dir, svc, p, claimed)
			}
			r := set.cgroupSpawner(dir, self.Record())
			if (r != nil) != (len(spawns) > 0) || r != nil && !spawns[r] {
				t.Fatalf("graph %d, step %d: %s holds processes of %v, the scan says %v", g, step, dir, r, spawns)
			}
			for _, b := range []bool{svc != nil, r != nil} {
				if b {
					yes++
				} else {
					no++
				}
			}
		}
	}
	if yes < 2000 || no < 2000 {
		t.Fatalf("%d yes, %d no: the test looks at one answer only", yes, no)
	}
}

// Records that went are not kept for a question that does not come.
func TestCgroupIndexKeepsNoOldRecords(t *testing.T) {
	set := NewServiceSet(&testLogger{})
	s := NewScriptedService(set, "s")
	set.AddService(s)
	set.CgroupClaimedBy("/c", "")
	for range 5000 {
		nu := NewScriptedService(set, "s")
		set.ReplaceService(set.FindService("s", false), nu)
	}
	if n := len(set.cgroups.noted); n > 2000 {
		t.Errorf("%d records are kept", n)
	}
	set.FindService("s", false).Record().SetCgroupPath("/c/s")
	if by, _ := set.CgroupClaimedBy("/c", ""); by != set.FindService("s", false) {
		t.Errorf("/c claimed by %v", by)
	}
	if n := len(set.cgroups.in); n != 1 {
		t.Errorf("%d services in the index, want 1", n)
	}
}

// Each start asks who else holds processes in the cgroups above it.
func TestCgroupHoldersCostLinear(t *testing.T) {
	run := func(n int) time.Duration {
		set := NewServiceSet(&testLogger{})
		all := make([]Service, n)
		for i := range all {
			all[i] = NewScriptedService(set, fmt.Sprintf("s%d", i))
			all[i].Record().SetSlice("x.slice")
			set.AddService(all[i])
		}
		begin := time.Now()
		for _, s := range all {
			r := s.Record()
			r.enterCgroup()
			if by := r.cgroupHolders()("/sys/fs/cgroup/x.slice"); by != "" {
				t.Fatal(by)
			}
		}
		return time.Since(begin)
	}
	const n = 300
	small, big := time.Duration(1<<62), time.Duration(1<<62)
	for range 5 {
		small = min(small, run(n))
		big = min(big, run(4*n))
	}
	t.Logf("%d: %v, %d: %v", n, small, 4*n, big)
	if ratio := float64(big) / float64(small); ratio > 9 {
		t.Errorf("4 times the services cost %.1f times the look, want about 4", ratio)
	}
}
