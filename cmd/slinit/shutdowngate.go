package main

import (
	"sync"
	"sync/atomic"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// shutdownGate is the control server's ShutdownFunc for the life of the
// process. The control server listens before the boot services are
// started, so a request can arrive while there is no event loop to
// carry it out: until one is handed over, a request is held, and it is
// forwarded to the loop the moment there is one.
//
// It is one value, installed before the server starts and never
// replaced, because the server's connection goroutines read the
// function without a lock. Swapping the function at hand-over was a
// data race, and it could lose a request: a handler that had loaded the
// holder just before the swap stored its request after main had already
// drained the held slot, and the client had its ACK for a shutdown that
// never came. Whether to hold or forward is now decided under the same
// lock that hand-over takes.
type shutdownGate struct {
	mu      sync.Mutex
	handler func(service.ShutdownType, uint8) // nil: no event loop, hold
	held    bool
	st      service.ShutdownType
	flags   uint8
	// wake is signalled when a request is held, for whoever waits
	// without an event loop (the boot-failure menus) to Take it.
	wake chan struct{}
	// logf reports a request that is not acted on. May be nil.
	logf func(format string, args ...any)
	// inFlight counts handler calls made outside the lock and not
	// yet returned; idle is broadcast when it drops to zero.
	inFlight int
	idle     *sync.Cond
}

func newShutdownGate(logf func(format string, args ...any)) *shutdownGate {
	g := &shutdownGate{logf: logf, wake: make(chan struct{}, 1)}
	g.idle = sync.NewCond(&g.mu)
	return g
}

// Request is the ShutdownFunc: forward to the event loop, or hold.
func (g *shutdownGate) Request(st service.ShutdownType, flags uint8) {
	g.mu.Lock()
	if h := g.handler; h != nil {
		g.inFlight++
		g.mu.Unlock()
		defer g.returned()
		h(st, flags)
		return
	}
	defer g.mu.Unlock()
	g.holdLocked(st, flags)
}

// returned ends what inFlight counts.
func (g *shutdownGate) returned() {
	g.mu.Lock()
	if g.inFlight--; g.inFlight == 0 {
		g.idle.Broadcast()
	}
	g.mu.Unlock()
}

// Ask runs f, which asks an event loop for a shutdown past the handler;
// Reclaim waits for it as for a Request.
func (g *shutdownGate) Ask(f func()) {
	g.mu.Lock()
	g.inFlight++
	g.mu.Unlock()
	defer g.returned()
	f()
}

// Hold keeps a request for the next event loop, or for whoever Takes it,
// though one is taking requests now. It reports whether it is the one held.
func (g *shutdownGate) Hold(st service.ShutdownType, flags uint8) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.holdLocked(st, flags)
}

// holdLocked is Hold. Caller holds g.mu.
func (g *shutdownGate) holdLocked(st service.ShutdownType, flags uint8) bool {
	// A held remain gives way to a real shutdown: at a boot-failure
	// menu it is dropped (see Take's callers), and a poweroff behind
	// it would be dropped with it.
	if g.held && !(g.st == service.ShutdownRemain && st != service.ShutdownRemain) {
		// The client has its ACK either way; at least say which of
		// the two will happen.
		if g.logf != nil {
			g.logf("Shutdown (%s) requested while a %s is already pending; the %s goes ahead",
				st, g.st, g.st)
		}
		return false
	}
	g.st, g.flags, g.held = st, flags, true
	// A remain (stop every service, keep running) is for an event
	// loop to carry out, not a menu: it does not wake one.
	if st == service.ShutdownRemain {
		return true
	}
	select {
	case g.wake <- struct{}{}:
	default:
	}
	return true
}

// shutdownRequester is the event loop, for passToLoop.
type shutdownRequester interface {
	RequestShutdown(st service.ShutdownType, kill bool) service.ShutdownType
}

// passToLoop asks loop for the shutdown st. A remain ends in another event
// loop and not in the end of the machine, so a real shutdown asked for
// while one is stopping the services is held for that loop: the loop it
// came to ignored it, and the machine stayed up with nothing running
// though the client had been told yes. Called from the gate's handler,
// which Reclaim waits for: the request is held before the next HandOver.
//
// Not for the remain of a switch-root (switching), as before: the next
// loop would take the machine down beside the switch (see switchRootBusy).
func (g *shutdownGate) passToLoop(loop shutdownRequester, st service.ShutdownType, flags uint8, kill bool, switching *atomic.Bool) {
	g.holdPastRemain(loop.RequestShutdown(st, kill), st, flags, switching)
}

// holdPastRemain holds st if under, the shutdown under way, is a remain
// that ignored it (see passToLoop), and reports whether it did.
func (g *shutdownGate) holdPastRemain(under, st service.ShutdownType, flags uint8, switching *atomic.Bool) bool {
	return under == service.ShutdownRemain && st != service.ShutdownRemain && !switching.Load() && g.Hold(st, flags)
}

// Ready reports whether an event loop is taking requests.
func (g *shutdownGate) Ready() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.handler != nil
}

// Wake delivers after a request has been held. Pair it with Take.
func (g *shutdownGate) Wake() <-chan struct{} { return g.wake }

// Take removes and returns the held request, for a caller that has no
// event loop to hand it to and carries it out itself.
func (g *shutdownGate) Take() (service.ShutdownType, uint8, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.wake:
	default:
	}
	held := g.held
	g.held = false
	return g.st, g.flags, held
}

// HandOver makes h the request handler and passes it a request held
// until now. Called with each new event loop, before it runs.
func (g *shutdownGate) HandOver(h func(service.ShutdownType, uint8)) {
	g.mu.Lock()
	g.handler = h
	held, st, flags := g.held, g.st, g.flags
	g.held = false
	// The request is passed on here; a wake left behind would
	// interrupt a later menu with nothing held.
	select {
	case <-g.wake:
	default:
	}
	g.mu.Unlock()
	if held {
		h(st, flags)
	}
}

// Reclaim goes back to holding requests: the event loop has returned,
// and a request sent to it now would be acknowledged and dropped. It
// waits for a handler call already under way, so that once it returns
// whatever that call did to the loop is in place for main to read
// (GetShutdownType), rather than landing after main has looked.
func (g *shutdownGate) Reclaim() {
	g.mu.Lock()
	g.handler = nil
	for g.inFlight > 0 {
		g.idle.Wait()
	}
	g.mu.Unlock()
}
