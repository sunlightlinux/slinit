package service

import (
	"fmt"
	"math/rand"
	"testing"
	"time"
)

// costRatio is how many times longer run(4*n) takes than run(n), each
// taken as its fastest of several turns, the two in alternation. Linear
// work gives 4 or a little more, quadratic work 16. run returns the time
// of the part that counts, without its setup.
func costRatio(n int, run func(n int) time.Duration) float64 {
	small, big := time.Duration(1<<62), time.Duration(1<<62)
	for range 7 {
		small = min(small, run(n))
		big = min(big, run(4*n))
	}
	return float64(big) / float64(small)
}

// A stop waiting for N dependents that go down one by one went through
// those already down again after each: N^2.
func TestStopWaitCostLinear(t *testing.T) {
	ratio := costRatio(2000, func(n int) time.Duration {
		set, base, leaves := stoppingBase(n)
		begin := time.Now()
		stopOneByOne(t, set, base, leaves, false)
		return time.Since(begin)
	})
	if ratio > 9 {
		t.Errorf("4 times the dependents cost %.1f times the stop, want about 4", ratio)
	}
}

// Wherever stopCheckDependents begins, its answer is that of a look at
// every dependent, while states, waits and the edges themselves change.
func TestStopCheckDependentsAnswer(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	set, _ := newTestSet()
	base := NewInternalService(set, "base")
	rec := base.Record()
	types := []DependencyType{DepRegular, DepWaitsFor, DepMilestone, DepAfter}
	states := []ServiceState{StateStopped, StateStopped, StateStopped, StateStopping, StateStarted}
	blocked := 0
	for i := range 20000 {
		switch n := len(rec.dependents); {
		case n < 2 || n < 12 && rnd.Intn(8) == 0:
			s := NewInternalService(set, fmt.Sprint("s", i))
			s.Record().AddDep(base, types[rnd.Intn(len(types))])
		case rnd.Intn(8) == 0:
			d := rec.dependents[rnd.Intn(n)]
			d.From.Record().RmDep(base, d.DepType)
		default:
			d := rec.dependents[rnd.Intn(n)]
			d.WaitingOn = rnd.Intn(4) == 0
			d.From.Record().state.Store(states[rnd.Intn(len(states))])
		}
		want := true
		for _, d := range rec.dependents {
			if d.IsHard() && !d.WaitingOn && d.From.State() != StateStopped {
				want = false
			}
		}
		if !want {
			blocked++
		}
		if got := rec.stopCheckDependents(); got != want {
			t.Fatalf("step %d: %v with %d dependents, want %v", i, got, len(rec.dependents), want)
		}
	}
	if blocked < 1000 || blocked > 19000 {
		t.Fatalf("%d of 20000 steps blocked: the test looks at one answer only", blocked)
	}
}

// BenchmarkDependentsStopOneByOne: a base told to stop waits for N
// dependents that go down one at a time, in the order they were added
// (fwd) or the reverse (rev), and is asked again after each.
func BenchmarkDependentsStopOneByOne(b *testing.B) {
	for _, n := range []int{250, 1000, 4000} {
		for _, order := range []string{"fwd", "rev"} {
			b.Run(fmt.Sprint(n, order), func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					b.StopTimer()
					set, base, leaves := stoppingBase(n)
					b.StartTimer()
					stopOneByOne(b, set, base, leaves, order == "rev")
				}
			})
		}
	}
}

// slowStopService is an internal service whose stop completes only when
// the test calls Stopped.
type slowStopService struct{ InternalService }

func (s *slowStopService) BringDown() {}

// stoppingBase is a base in STOPPING with n dependents in STOPPING.
func stoppingBase(n int) (*ServiceSet, Service, []*slowStopService) {
	set, _ := newTestSet()
	base := NewInternalService(set, "base")
	set.AddService(base)
	var leaves []*slowStopService
	for i := range n {
		s := &slowStopService{}
		s.ServiceRecord = *NewServiceRecord(s, set, fmt.Sprintf("leaf-%d", i), TypeInternal)
		set.AddService(s)
		s.Record().AddDep(base, DepRegular)
		set.StartService(s)
		leaves = append(leaves, s)
	}
	set.StopAllServices(ShutdownHalt)
	return set, base, leaves
}

func stopOneByOne(tb testing.TB, set *ServiceSet, base Service, leaves []*slowStopService, rev bool) {
	for j := range leaves {
		if base.State() != StateStopping {
			tb.Fatalf("base %v with %d dependents still up", base.State(), len(leaves)-j)
		}
		s := leaves[j]
		if rev {
			s = leaves[len(leaves)-1-j]
		}
		set.WithGraphLock(func() {
			s.Stopped()
			set.processQueuesLocked()
		})
	}
	if base.State() != StateStopped {
		tb.Fatalf("base %v with every dependent down", base.State())
	}
}
