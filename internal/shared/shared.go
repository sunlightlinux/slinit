// Package shared bounds work that callers a daemon does not control can
// ask for, such as starting a process to answer a D-Bus call.
package shared

import (
	"sync"
	"sync/atomic"
)

// Result shares the runs of a function among the callers waiting for it.
// One run goes on at a time, and a caller takes the result of any run that
// began after it asked. So no caller gets an answer older than its
// question, and however many ask at once, each waits for at most two runs.
type Result[T any] struct {
	begun atomic.Uint64 // runs begun so far
	mu    sync.Mutex
	n     uint64 // the run val is from
	val   T
}

// Get returns the result of f, from a run of its own or a shared one. The
// callers share the value and must not change it.
func (r *Result[T]) Get(f func() T) T {
	return r.get(r.begun.Load(), f)
}

func (r *Result[T]) get(asked uint64, f func() T) T {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.n > asked {
		return r.val
	}
	n := r.begun.Add(1)
	val := f() // a panic leaves the earlier result, which nobody new takes
	r.val, r.n = val, n
	return val
}
