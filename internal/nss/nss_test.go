package nss

import (
	"context"
	"errors"
	"os/user"
	"sync/atomic"
	"testing"
	"time"
)

func limit(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// Look-ups that get no answer hold one call for a name, whatever the number
// of callers, and each caller leaves when its context ends.
func TestOneCallForAName(t *testing.T) {
	var cs calls[int]
	var n atomic.Int32
	answer := make(chan struct{})
	defer close(answer)
	stuck := func(string) (int, error) { n.Add(1); <-answer; return 7, nil }
	for range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
		if _, err := cs.do(ctx, "ann", stuck); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error %v", err)
		}
		cancel()
	}
	if v, err := cs.do(limit(t), "bob", func(string) (int, error) { return 3, nil }); v != 3 || err != nil {
		t.Errorf("another name: %d, %v", v, err)
	}
	if got := n.Load(); got > 1 {
		t.Errorf("%d calls for one name", got)
	}
}

// Who asks while a look-up runs gets the answer of one begun later, the same
// for all of them: the user may have been created, or changed, since.
func TestJoinersShareANewCall(t *testing.T) {
	for _, old := range []error{nil, user.UnknownUserError("ann")} {
		var cs calls[int]
		var n atomic.Int32
		began, answer := make(chan struct{}), make(chan struct{})
		first := make(chan int, 1)
		go func() {
			v, _ := cs.do(context.Background(), "ann", func(string) (int, error) {
				close(began)
				<-answer
				return 100, old
			})
			first <- v
		}()
		<-began
		got := make(chan int, 5)
		for range 5 {
			ctx := &doneSeen{Context: limit(t), seen: make(chan struct{})}
			go func() {
				v, _ := cs.do(ctx, "ann", func(string) (int, error) { n.Add(1); return 200, nil })
				got <- v
			}()
			<-ctx.seen // it waits
		}
		close(answer)
		for range 5 {
			if v := <-got; v != 200 {
				t.Errorf("after %v: %d, the old answer", old, v)
			}
		}
		if v := <-first; v != 100 || n.Load() != 1 {
			t.Errorf("after %v: the first got %d; %d calls for the others", old, v, n.Load())
		}
		cs.mu.Lock()
		if len(cs.m) != 0 {
			t.Error("a call is kept")
		}
		cs.mu.Unlock()
	}
}

// doneSeen tells when Done is first asked for.
type doneSeen struct {
	context.Context
	seen chan struct{}
	told atomic.Bool
}

func (d *doneSeen) Done() <-chan struct{} {
	if d.told.CompareAndSwap(false, true) {
		close(d.seen)
	}
	return d.Context.Done()
}

func TestNotFound(t *testing.T) {
	for _, err := range []error{user.UnknownUserError("x"), user.UnknownUserIdError(5), user.UnknownGroupError("x")} {
		if !NotFound(err) {
			t.Errorf("%v", err)
		}
	}
	if NotFound(context.DeadlineExceeded) || NotFound(errors.New("input/output error")) {
		t.Error("no answer taken for \"not found\"")
	}
}
