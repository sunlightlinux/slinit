package main

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// loopUnder is an event loop that took a shutdown of the type it holds.
type loopUnder service.ShutdownType

func (l loopUnder) RequestShutdown(service.ShutdownType, bool) service.ShutdownType {
	return service.ShutdownType(l)
}

// A power-off asked for while a remain is stopping the services was
// answered yes and lost: the loop that ignored it ends, and the next one
// knew nothing of it. Any other shutdown under way ends the machine, and
// the remain of a switch-root ends in the new root's init.
func TestAShutdownDuringARemainIsHeldForTheNextLoop(t *testing.T) {
	for _, c := range []struct {
		name      string
		under, st service.ShutdownType
		switching bool
		held      bool
	}{
		{"poweroff during a remain", service.ShutdownRemain, service.ShutdownPoweroff, false, true},
		{"remain during a remain", service.ShutdownRemain, service.ShutdownRemain, false, false},
		{"poweroff during a reboot", service.ShutdownReboot, service.ShutdownPoweroff, false, false},
		{"the one that started", service.ShutdownPoweroff, service.ShutdownPoweroff, false, false},
		{"poweroff during a switch-root", service.ShutdownRemain, service.ShutdownPoweroff, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := newShutdownGate(nil)
			var switching atomic.Bool
			switching.Store(c.switching)
			g.HandOver(func(st service.ShutdownType, flags uint8) {
				g.passToLoop(loopUnder(c.under), st, flags, false, &switching)
			})
			g.Request(c.st, 1)
			g.Reclaim()
			var got []service.ShutdownType
			g.HandOver(func(st service.ShutdownType, flags uint8) {
				if flags != 1 {
					t.Errorf("flags %d, want those of the request", flags)
				}
				got = append(got, st)
			})
			if held := len(got) == 1 && got[0] == c.st; held != c.held || len(got) > 1 {
				t.Errorf("the next loop got %v, want the request held: %v", got, c.held)
			}
		})
	}
}

// A service's action and its reboot-argument go to the loop past the gate's
// handler. Reclaim waits for one under way all the same, and the caller
// learns whether its request is the one that is held.
func TestReclaimWaitsForAnActionPastTheHandler(t *testing.T) {
	g := newShutdownGate(nil)
	var switching atomic.Bool
	g.HandOver(func(service.ShutdownType, uint8) {})
	asking, reclaimed := make(chan struct{}), make(chan struct{})
	var held, second bool
	go g.Ask(func() {
		close(asking)
		select {
		case <-reclaimed:
			t.Error("Reclaim did not wait for the request")
		case <-time.After(20 * time.Millisecond):
		}
		held = g.holdPastRemain(service.ShutdownRemain, service.ShutdownReboot, 0, &switching)
		second = g.holdPastRemain(service.ShutdownRemain, service.ShutdownHalt, 0, &switching)
	})
	<-asking
	g.Reclaim()
	close(reclaimed)
	if !held || second {
		t.Errorf("held %v, the one after it %v; want the first alone", held, second)
	}
	if st, _, ok := g.Take(); !ok || st != service.ShutdownReboot {
		t.Errorf("held for the next loop: %v %v, want the reboot", st, ok)
	}
}
