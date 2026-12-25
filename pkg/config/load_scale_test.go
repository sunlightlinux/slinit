package config

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// layeredServices is n services in the deep shape of scaleDeps, with
// their edges, in no loader.
func layeredServices(n int) (*service.ServiceSet, []service.Service) {
	set := service.NewServiceSet(&testReloadLogger{})
	all := make([]service.Service, n)
	for i := range n {
		all[i] = service.NewInternalService(set, fmt.Sprintf("s%d", i))
		set.AddService(all[i])
		if on, after, ok := scaleDeps(i, n, true); ok {
			all[i].Record().AddDep(all[on[0]], service.DepRegular)
			all[i].Record().AddDep(all[on[1]], service.DepRegular)
			all[i].Record().AddDep(all[after], service.DepAfter)
		}
	}
	return set, all
}

// Once a tree is loaded, its services are checked for loops. Walking what
// is below each of them in turn cost the square of the tree's size.
func TestLoadCycleCheckCostLinear(t *testing.T) {
	run := func(n int) time.Duration {
		set, all := layeredServices(n)
		dl := NewDirLoader(set, nil)
		dl.touched = all
		begin := time.Now()
		if err := dl.settleLoad(all[n-1], nil); err != nil {
			t.Fatal(err)
		}
		return time.Since(begin)
	}
	const n = 500
	small, big := time.Duration(1<<62), time.Duration(1<<62)
	for range 7 {
		small = min(small, run(n))
		big = min(big, run(4*n))
	}
	if ratio := float64(big) / float64(small); ratio > 9 {
		t.Errorf("4 times the services cost %.1f times the check, want about 4", ratio)
	}
}

// onCycle over a set of services is findCycle asked of each: on graphs of
// every density, with every type of edge, for both kinds of loop.
func TestOnCycleAgreesWithFindCycle(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	types := []service.DependencyType{service.DepRegular, service.DepWaitsFor, service.DepSoft,
		service.DepAfter, service.DepBefore, service.DepMilestone}
	loops := 0
	const graphs = 4000
	for g := range graphs {
		set := service.NewServiceSet(&testReloadLogger{})
		all := make([]service.Service, 2+rnd.Intn(7))
		for i := range all {
			all[i] = service.NewInternalService(set, fmt.Sprintf("s%d", i))
		}
		for range rnd.Intn(2 * len(all)) {
			from, to := all[rnd.Intn(len(all))], all[rnd.Intn(len(all))]
			from.Record().AddDep(to, types[rnd.Intn(len(types))])
		}
		for kind, follow := range map[string]func(service.DependencyType) bool{
			"waits": service.DependencyType.Waits, "holds": service.DependencyType.Holds,
		} {
			want := false
			for _, s := range all {
				want = want || findCycle(s, follow) != nil
			}
			if want {
				loops++
			}
			if got := onCycle(all, follow); got != want {
				t.Fatalf("graph %d, %s: onCycle %v, findCycle of each %v", g, kind, got, want)
			}
		}
	}
	if loops < graphs/5 || loops > 2*graphs*4/5 {
		t.Fatalf("%d loops in %d graphs: the test looks at one answer only", loops, graphs)
	}
}

// Reloading every service of a set whose services are ordered after others
// searched most of the graph for each: the square of its size.
func TestReloadAllCostLinear(t *testing.T) {
	setup := func(n int) (*DirLoader, []service.Service) {
		dir := t.TempDir()
		boot := "type = internal\n"
		for i := range n {
			body := "type = internal\n"
			for j := max(0, i-5); j < i; j++ {
				body += fmt.Sprintf("after = s%d\n", j)
			}
			boot += fmt.Sprintf("waits-for = s%d\n", i)
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("s%d", i)), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "boot"), []byte(boot), 0o644); err != nil {
			t.Fatal(err)
		}
		set := service.NewServiceSet(&testReloadLogger{})
		dl := NewDirLoader(set, []string{dir})
		set.SetLoader(dl)
		if _, err := dl.LoadService("boot"); err != nil {
			t.Fatal(err)
		}
		return dl, set.ListServices()
	}
	run := func(dl *DirLoader, all []service.Service) time.Duration {
		begin := time.Now()
		for _, s := range all {
			if _, err := dl.ReloadService(s); err != nil {
				t.Fatal(err)
			}
		}
		return time.Since(begin)
	}
	const n = 500
	dlSmall, allSmall := setup(n)
	dlBig, allBig := setup(4 * n)
	small, big := time.Duration(1<<62), time.Duration(1<<62)
	for range 5 {
		small = min(small, run(dlSmall, allSmall))
		big = min(big, run(dlBig, allBig))
	}
	if ratio := float64(big) / float64(small); ratio > 8 {
		t.Errorf("4 times the services cost %.1f times the reload, want about 4", ratio)
	}
}

// The short way out of a search for a loop gives the answer of the whole
// search, on graphs that change between two reloads as well.
func TestLoopFreeAgreesWithTheSearch(t *testing.T) {
	was := smallSearch
	defer func() { smallSearch = was }()
	rnd := rand.New(rand.NewSource(2))
	types := []service.DependencyType{service.DepRegular, service.DepWaitsFor, service.DepSoft,
		service.DepAfter, service.DepBefore}
	loops, short := 0, 0
	for g := range 1500 {
		set := service.NewServiceSet(&testReloadLogger{})
		dl := NewDirLoader(set, nil)
		all := make([]service.Service, 3+rnd.Intn(6))
		for i := range all {
			all[i] = service.NewInternalService(set, fmt.Sprintf("s%d", i))
			set.AddService(all[i])
			dl.noteSystemd(all[i].Name(), rnd.Intn(3) == 0)
		}
		type edge struct {
			from, to service.Service
			t        service.DependencyType
		}
		var edges []edge
		for step := range 12 {
			switch k := rnd.Intn(8); {
			case k < 4:
				// Mostly down the list, so that many graphs have no loop.
				i, j := rnd.Intn(len(all)), rnd.Intn(len(all))
				if i < j && rnd.Intn(8) > 0 {
					i, j = j, i
				}
				e := edge{all[i], all[j], types[rnd.Intn(len(types))]}
				e.from.Record().AddDep(e.to, e.t)
				edges = append(edges, e)
			case k < 6 && len(edges) > 0:
				i := rnd.Intn(len(edges))
				edges[i].from.Record().RmDep(edges[i].to, edges[i].t)
				edges = append(edges[:i], edges[i+1:]...)
			}
			svc := all[rnd.Intn(len(all))]
			desc := &ServiceDescription{}
			name := func(s service.Service, dt service.DependencyType) {
				switch dt {
				case service.DepRegular:
					desc.DependsOn = append(desc.DependsOn, s.Name())
				case service.DepWaitsFor:
					desc.WaitsFor = append(desc.WaitsFor, s.Name())
				case service.DepSoft:
					desc.Wants = append(desc.Wants, s.Name())
				case service.DepAfter:
					desc.After = append(desc.After, s.Name())
				}
			}
			for _, d := range svc.Record().Dependencies() {
				name(d.To, d.DepType)
			}
			if rnd.Intn(3) == 0 {
				name(all[rnd.Intn(len(all))], types[rnd.Intn(len(types))])
			}
			smallSearch = 1 << 30
			want, wantPath := dl.checkCycle(svc, desc) != nil, findStartCycle(svc) != nil
			smallSearch = 1
			got := dl.checkCycle(svc, desc) != nil
			gotPath := findCycleUnless(svc, service.DependencyType.Waits, dl.loopFree) != nil
			if got != want || gotPath != wantPath {
				t.Fatalf("graph %d, step %d, %s: refused %v and loop %v, the whole search says %v and %v",
					g, step, svc.Name(), got, gotPath, want, wantPath)
			}
			if want {
				loops++
			}
			if dl.loopFree() {
				short++
			}
		}
	}
	if loops < 1000 || short < 1000 {
		t.Fatalf("%d loops, %d graphs without: the test looks at one answer only", loops, short)
	}
}

// A service with a cgroup of its own and a filter, or managed-oom, is refused
// when another's cgroup is in there: loading each looked at all the others.
func TestLoadSharedCgroupCheckCostLinear(t *testing.T) {
	run := func(setting string, n int) time.Duration {
		set := service.NewServiceSet(&testReloadLogger{})
		dl := NewDirLoader(set, nil)
		begin := time.Now()
		for i := range n {
			name := fmt.Sprintf("s%d", i)
			desc, err := Parse(strings.NewReader(fmt.Sprintf(
				"type = process\ncommand = /bin/true\ncgroup = /sys/fs/cgroup/z/%s\n%s\n", name, setting)), name, name)
			if err != nil {
				t.Fatal(err)
			}
			if msg := dl.cgroupFilterShared(name, desc) + dl.managedOOMCgroupProblem(name, desc); msg != "" {
				t.Fatal(msg)
			}
			s := service.NewProcessService(set, name)
			s.Record().SetCgroupPath(desc.CgroupPath)
			set.AddService(s)
		}
		return time.Since(begin)
	}
	for _, setting := range []string{"device-policy = closed", "managed-oom-memory-pressure = kill"} {
		const n = 500
		small, big := time.Duration(1<<62), time.Duration(1<<62)
		// More rounds while it looks bad: on a loaded machine five may all
		// have been disturbed. A quadratic check stays bad.
		for round := 0; round < 5 || round < 30 && big > 9*small; round++ {
			small = min(small, run(setting, n))
			big = min(big, run(setting, 4*n))
		}
		if ratio := float64(big) / float64(small); ratio > 9 {
			t.Errorf("%s: 4 times the services cost %.1f times the check, want about 4", setting, ratio)
		}
	}
}
