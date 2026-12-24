package process

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestUntilKilled(t *testing.T) {
	own := errors.New("own")
	if err := UntilKilled(context.Background(), 0, func() error { return own }); err != own {
		t.Errorf("a child that ends: %v, want its own error", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	hold := make(chan struct{})
	defer close(hold)
	if err := UntilKilled(ctx, time.Millisecond, func() error { <-hold; return own }); err != ErrUnkillable {
		t.Errorf("a child that outlives its kill: %v, want ErrUnkillable", err)
	}
	// One that the kill ends is waited for.
	if err := UntilKilled(ctx, 30*time.Second, func() error { time.Sleep(time.Millisecond); return own }); err != own {
		t.Errorf("a child that its kill ends: %v, want its own error", err)
	}
}
