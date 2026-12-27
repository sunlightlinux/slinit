package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// Who is calling is the bus daemon's to say. When it does not, the method
// that asked is refused after a while; it waited for good.
func TestCallerQuestionsHaveABound(t *testing.T) {
	prev := busNameTimeout
	busNameTimeout = 20 * time.Millisecond
	t.Cleanup(func() { busNameTimeout = prev })
	conn, _ := dbustest.Peer(t) // nobody reads, nobody answers
	m := &manager{conn: conn}
	for what, ask := range map[string]func() (uint32, error){
		"the uid": func() (uint32, error) { return m.callerUID(":1.5") },
		"the pid": func() (uint32, error) { p, err := m.callerProc(":1.5"); return p.pid, err },
	} {
		done := make(chan error, 1)
		go func() { _, err := ask(); done <- err }()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("%s: %v, want a timeout", what, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("asking for %s does not end", what)
		}
	}
}
