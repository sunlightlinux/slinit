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
// of callers, and each caller leaves when its context ends. An answer is for
// all who wait.
func TestOneCallForAName(t *testing.T) {
	var cs calls[int]
	var n atomic.Int32
	answer := make(chan struct{})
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
	close(answer)
	if v, err := cs.do(limit(t), "ann", stuck); v != 7 || err != nil {
		t.Errorf("%d, %v", v, err)
	}
	if got := n.Load(); got > 2 { // 2: the first had just returned
		t.Errorf("%d calls for one name", got)
	}
}

// A look-up that joins one begun earlier does not take "no such user" from
// it: the user may be there since.
func TestJoinedFailureIsAskedAgain(t *testing.T) {
	var cs calls[int]
	began, answer := make(chan struct{}), make(chan struct{})
	go cs.do(context.Background(), "ann", func(string) (int, error) {
		close(began)
		<-answer
		return 0, user.UnknownUserError("ann")
	})
	<-began
	ctx := &doneSeen{Context: limit(t), seen: make(chan struct{})}
	got := make(chan int)
	go func() {
		v, _ := cs.do(ctx, "ann", func(string) (int, error) { return 7, nil })
		got <- v
	}()
	<-ctx.seen // it waits for the first one
	close(answer)
	if v := <-got; v != 7 {
		t.Errorf("%d: the old answer", v)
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
