package main

import (
	"io"
	"log"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/autofs"
)

// TestExpirySweepOffLoop: AUTOFS_IOC_EXPIRE_MULTI does not return
// until the daemon has answered the EXPIRE packet it queues, and the
// event loop is what reads that packet. A sweep run on the loop
// waits on itself for good. It must run elsewhere, one at a time.
func TestExpirySweepOffLoop(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32
	d := &daemon{
		cfg:          &daemonConfig{},
		logger:       log.New(io.Discard, "", 0),
		activeMounts: []*autofs.AutofsMount{{}},
		expire: func(*autofs.AutofsMount) (int, error) {
			calls.Add(1)
			<-release // the kernel waiting for the loop to answer
			return 1, nil
		},
	}
	returned := make(chan struct{})
	go func() {
		d.startExpirySweep()
		d.startExpirySweep() // a tick while the first sweep still runs
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("the expiry sweep blocked the event loop waiting for an EXPIRE answer only the loop can give")
	}
	time.Sleep(50 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Errorf("%d sweeps running at once, want 1", n)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	running := func() bool { _, ok := d.sweeping.Load(d.activeMounts[0]); return ok }
	for running() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	d.startExpirySweep()
	deadline = time.Now().Add(2 * time.Second)
	for calls.Load() != 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := calls.Load(); n != 2 {
		t.Errorf("no new sweep after the first finished (calls=%d)", n)
	}
}

// One sweep went over all the mounts in turn: a umount(2) that hung on one
// of them ended expiry for every other.
func TestHungExpiryHoldsUpNoOtherMount(t *testing.T) {
	hung, idle := &autofs.AutofsMount{}, &autofs.AutofsMount{}
	release := make(chan struct{})
	defer close(release)
	swept := make(chan struct{}, 8)
	d := &daemon{
		cfg:          &daemonConfig{},
		logger:       log.New(io.Discard, "", 0),
		activeMounts: []*autofs.AutofsMount{hung, idle},
		expire: func(am *autofs.AutofsMount) (int, error) {
			if am == hung {
				<-release
				return 0, nil
			}
			swept <- struct{}{}
			return 0, nil
		},
	}
	for i := range 2 {
		deadline := time.Now().Add(10 * time.Second)
		for { // the sweep before may not have left the map yet
			d.startExpirySweep()
			select {
			case <-swept:
			case <-time.After(20 * time.Millisecond):
				if time.Now().Before(deadline) {
					continue
				}
				t.Fatalf("sweep %d: the other mount was not looked at", i+1)
			}
			break
		}
	}
}
