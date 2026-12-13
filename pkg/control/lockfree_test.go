package control

import (
	"sync"
	"testing"
	"time"
)

// What decides, after a handler panicked, between closing its
// connection and PID 1's crash path: a lock the handler left held is
// never released, one another goroutine holds for a moment is.
func TestLockFree(t *testing.T) {
	oldWrite, oldWait := writeDeadline, lockFreeWait
	writeDeadline, lockFreeWait = 50*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { writeDeadline, lockFreeWait = oldWrite, oldWait })

	var mu sync.Mutex
	if !lockFree(&mu) {
		t.Error("a free mutex reported as held")
	}
	if !mu.TryLock() {
		t.Fatal("lockFree left the mutex locked")
	}
	// Held for less than the allowance: a write in progress.
	time.AfterFunc(20*time.Millisecond, mu.Unlock)
	if !lockFree(&mu) {
		t.Error("a mutex released within the allowance reported as held")
	}
	// Held for good: leaked by a panic.
	mu.Lock()
	start := time.Now()
	if lockFree(&mu) {
		t.Error("a mutex never released reported as free")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("gave up after %v, want about 100ms", d)
	}

	var rw sync.RWMutex
	rw.RLock()
	if lockFree(&rw) {
		t.Error("a read-locked RWMutex reported as free")
	}
	rw.RUnlock()
	if !lockFree(&rw) {
		t.Error("a free RWMutex reported as held")
	}
}
