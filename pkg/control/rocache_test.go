package control

import (
	"net"
	"testing"
)

// The read-only socket recovers a panic of its own code and carries on
// (crashguard.Serving), so no lock taken while answering may stay held
// by one: the cache's was unlocked by a plain call after build, and a
// panic in build left it locked for every later client.
func TestReadOnlyCacheUnlocksWhenBuildPanics(t *testing.T) {
	s := &Server{}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("build did not panic")
			}
		}()
		writeReadOnlyCached(a, s, roKindBootTime, func() []byte { panic("in build") })
	}()
	if !s.roList.mu.TryLock() {
		t.Fatal("the cache's lock is still held after a panic in build")
	}
	s.roList.mu.Unlock()
	if s.roList.buf[roKindBootTime] != nil {
		t.Error("a reply was cached from a build that panicked")
	}
}
