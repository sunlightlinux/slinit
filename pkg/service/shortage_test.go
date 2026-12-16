package service

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// What happens when a resource runs out, and whether slinit goes on as
// before once it is back.

// waitUntil polls cond, for at most 20 s.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for: %s", what)
		}
	}
}

// swapVar sets *p for the rest of the test. Registered before the test
// starts a service, it is undone after the service is stopped.
func swapVar[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

func noDescriptors() (*os.File, *os.File, error) {
	return nil, nil, os.NewSyscallError("pipe2", syscall.EMFILE)
}

// A producer whose restart finds no descriptor for its pipe must leave the
// mux usable: the second close of its stop channel was a panic in PID 1.
func TestSharedLoggerProducerWithoutDescriptors(t *testing.T) {
	mux, err := NewSharedLogMux()
	if err != nil {
		t.Fatal(err)
	}
	w, err := mux.AddProducer("web")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	real := newPipe
	swapVar(t, &newPipe, noDescriptors)
	for range 2 {
		if _, err := mux.AddProducer("web"); err == nil {
			t.Fatal("AddProducer without a descriptor: no error")
		}
	}
	newPipe = real
	w2, err := mux.AddProducer("web")
	if err != nil {
		t.Fatalf("AddProducer once there are descriptors: %v", err)
	}
	w2.Close()
	mux.RemoveProducer("web")
	mux.Close()
}

// recordingLogger keeps the text of what is logged.
type recordingLogger struct {
	testLogger
	text sync.Map // message -> times logged
}

func (l *recordingLogger) note(format string, args ...any) {
	n, _ := l.text.LoadOrStore(fmt.Sprintf(format, args...), new(atomic.Int32))
	n.(*atomic.Int32).Add(1)
}
func (l *recordingLogger) Error(format string, args ...any) { l.note(format, args...) }
func (l *recordingLogger) Info(format string, args ...any)  { l.note(format, args...) }

// count is how many messages containing part were logged.
func (l *recordingLogger) count(part string) int {
	n := 0
	l.text.Range(func(k, v any) bool {
		if strings.Contains(k.(string), part) {
			n += int(v.(*atomic.Int32).Load())
		}
		return true
	})
	return n
}

// failTimes makes the first n calls fail with EMFILE.
func failTimes(n int32) func() error {
	var calls atomic.Int32
	return func() error {
		if calls.Add(1) <= n {
			return os.NewSyscallError("open", syscall.EMFILE)
		}
		return nil
	}
}

// A producer that stopped does not keep its pipe until its next start.
func TestSharedLoggerStoppedProducerClosesPipe(t *testing.T) {
	mux, err := NewSharedLogMux()
	if err != nil {
		t.Fatal(err)
	}
	defer mux.Close()
	w, err := mux.AddProducer("web")
	if err != nil {
		t.Fatal(err)
	}
	mux.mu.Lock()
	p := mux.producers["web"]
	mux.mu.Unlock()
	w.Close() // the last writer is gone
	<-p.doneCh
	if _, err := p.pipeR.Read(make([]byte, 1)); !errors.Is(err, os.ErrClosed) {
		t.Errorf("reading the stopped producer's pipe: %v, want it closed", err)
	}
}
