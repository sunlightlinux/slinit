package shared

import (
	"sync"
	"testing"
)

// Every caller that asked before a run began takes that run's result.
func TestCallersShareARun(t *testing.T) {
	var r Result[int]
	runs := 0 // guarded by Result: one run at a time
	f := func() int { runs++; return runs }

	began, end := make(chan struct{}), make(chan struct{})
	first := make(chan int, 1)
	go func() {
		first <- r.Get(func() int { close(began); <-end; return f() })
	}()
	<-began
	// These ask while the first run goes on: it may have looked before
	// what they ask about changed, so they need a second, one for all.
	const callers = 50
	asked := r.begun.Load()
	got := make([]int, callers)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i] = r.get(asked, f) }()
	}
	close(end)
	wg.Wait()
	if v := <-first; v != 1 {
		t.Errorf("the first caller got run %d, want 1", v)
	}
	for i, v := range got {
		if v != 2 {
			t.Errorf("caller %d got run %d, want 2", i, v)
		}
	}
	if runs != 2 {
		t.Errorf("%d runs for %d callers, want 2", runs, callers+1)
	}
}

// A question asked after a run ended is not answered with its result.
func TestResultIsNeverOlderThanTheQuestion(t *testing.T) {
	var r Result[int]
	for want := 1; want <= 3; want++ {
		if got := r.Get(func() int { return want }); got != want {
			t.Errorf("got %d, want %d", got, want)
		}
	}
}

func TestPanicDoesNotBlockTheNextCaller(t *testing.T) {
	var r Result[int]
	func() {
		defer func() { _ = recover() }()
		r.Get(func() int { panic("no") })
	}()
	if got := r.Get(func() int { return 7 }); got != 7 {
		t.Errorf("got %d, want 7", got)
	}
}
