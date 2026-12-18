package config

import (
	"fmt"
	"math/rand"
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
