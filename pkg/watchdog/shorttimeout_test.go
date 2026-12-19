package watchdog

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A driver may take a timeout and use the longest it can do instead. The
// pings went on at the rate of the one asked for, too slow for the device,
// which then reset a healthy machine.
func TestOpenPingsForTheTimeoutTheDeviceTook(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wd")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { opened.Store(nil) })
	for _, c := range []struct {
		max               int
		interval          time.Duration
		wantTimeout, want time.Duration
	}{
		{16, 0, 16 * time.Second, 16 * time.Second / 3},
		{16, 2 * time.Second, 16 * time.Second, 2 * time.Second},
		{3600, 0, time.Minute, 20 * time.Second},
		{0, 0, time.Minute, 20 * time.Second}, // a driver that reports nothing
	} {
		fakeTimeoutIoctls(t, c.max, nil)
		f, err := Open(Config{Device: path, Timeout: time.Minute, Interval: c.interval})
		if err != nil {
			t.Fatal(err)
		}
		if f.Timeout() != c.wantTimeout || f.Interval() != c.want {
			t.Errorf("device max %ds, interval %v: timeout %v, pings every %v; want %v and %v",
				c.max, c.interval, f.Timeout(), f.Interval(), c.wantTimeout, c.want)
		}
		f.Close()
	}
}

// One failed write ended Run for good, with the device still armed: the
// machine was reset one timeout later. The device here is a pipe that is
// full, with a write deadline in the past, until it is read.
func TestRunPingsAgainAfterAFailure(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	w.SetWriteDeadline(time.Now().Add(-time.Second))
	f := &Feeder{cfg: Config{Timeout: 30 * time.Millisecond, Interval: 10 * time.Millisecond}, file: w}
	defer f.Close()
	pings := make(chan error, 16)
	f.OnPing = func(err error) { pings <- err }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()

	next := func(what string) error {
		select {
		case err := <-pings:
			return err
		case err := <-done:
			t.Fatalf("Run stopped (%v) waiting for %s: nothing feeds the armed device", err, what)
		case <-time.After(10 * time.Second):
			t.Fatalf("no %s", what)
		}
		return nil
	}
	if next("failed ping") == nil {
		t.Fatal("the first ping was reported as good")
	}
	w.SetWriteDeadline(time.Time{})
	if err := next("good ping"); err != nil {
		t.Fatalf("the ping after the failure: %v", err)
	}
}
