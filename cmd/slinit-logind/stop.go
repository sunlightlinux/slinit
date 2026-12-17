package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// stopTotal is the most a stop takes, from the signal to the exit: every
// step below counts against it. pam_slinit, whose call on the Varlink
// socket was dropped unread, waits for the next daemon, but when this
// process still owns the bus name three seconds later it takes it for one
// that goes on and sends its call there, where it would be lost. A stop
// with nothing in progress waits for nothing.
//
// stopAnswers is the part of it for answering the calls in progress, over
// Varlink and D-Bus together, so that the signals get at least what is
// left; calls still in progress then get what the signals did not need.
// stopClose is kept for closing the bus connection.
var (
	stopTotal   = 2 * time.Second
	stopAnswers = time.Second
	stopClose   = 250 * time.Millisecond
)

// errStopping is why the bus name was not taken after all.
var errStopping = errors.New("the daemon is stopping")

// ending tells the rest of the start, which runs beside the signal loop
// (serve), how far a stop has got. Its zero value is ready for use.
type ending struct {
	mu      sync.Mutex
	stop    chan struct{} // closed once a stop has begun
	started bool
	freed   bool // the stop is letting go of the bus name, or has
}

// channel is closed once a stop has begun.
func (e *ending) channel() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.channelLocked()
}

func (e *ending) channelLocked() chan struct{} {
	if e.stop == nil {
		e.stop = make(chan struct{})
	}
	return e.stop
}

func (e *ending) begin() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.started {
		e.started = true
		close(e.channelLocked())
	}
}

func (e *ending) begun() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.started
}

// release is called before the request to free the name goes out: a start
// that wins the name and finds it not called has won it before that
// request, which then frees it.
func (e *ending) release() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.freed = true
}

func (e *ending) released() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.freed
}

// answeredCalls are the D-Bus methods a stop waits for, the ones a login
// or a logout hangs on. Not others: one may be waiting for a password, or
// for the machine to wake.
func answeredCalls() *dbusservice.CallTracker {
	return dbusservice.TrackCalls("CreateSession", "CreateSessionWithPIDFD", "ReleaseSession")
}

// serve answers calls until the daemon is to exit, and returns its exit
// status. The signals are claimed before the first call can come in, over
// Varlink: their default action is to die at once, whatever is in
// progress. What is left of the start is finish, which may wait, for the
// bus among others; it runs beside the loop, so that a stop does not.
func (m *manager) serve(calls *dbusservice.CallTracker, finish func() error) int {
	// A channel each: a signal that finds its channel full is dropped, and
	// a burst of SIGHUPs must not cost the SIGTERM behind it. One of each
	// kind is enough.
	term, hup := make(chan os.Signal, 1), make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM, syscall.SIGINT)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(term)
	defer signal.Stop(hup)

	// io.systemd.Login over Varlink (varlink.go): pam_systemd and
	// pam_slinit register sessions there first, with no bus daemon in
	// the way. Not fatal: without it they fall back to D-Bus.
	vl, err := m.startVarlink()
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: varlink %s: %v\n", varlinkSocketPath, err)
	}
	finished := make(chan error, 1)
	go func() { finished <- finish() }()
	for {
		select {
		case <-hup:
			// systemd-logind re-reads its configuration on SIGHUP.
			m.reloadConfig()
			continue
		case <-term:
			m.stop(vl, calls)
			return 0
		case err := <-finished:
			if err == nil {
				continue
			}
			fmt.Fprintf(os.Stderr, "slinit-logind: %v\n", err)
		// A lost bus connection is an exit with an error, so the
		// supervisor starts us again: staying up without it left the
		// machine with no login1 until a reboot.
		case <-m.conn.Context().Done():
			fmt.Fprintln(os.Stderr, "slinit-logind: lost the system bus connection")
		}
		m.ending.begin()
		vl.stop(stopTotal) // logins there do not need the bus
		return 1
	}
}

// stop ends the daemon's work in order, within stopTotal. Calls that were
// read are answered first: nobody makes them again, and a login whose
// answer is lost fails.
func (m *manager) stop(vl *varlinkServer, calls *dbusservice.CallTracker) {
	m.ending.begin()
	end := time.Now().Add(stopTotal)
	answerBy, by := time.Now().Add(stopAnswers), end.Add(-stopClose)
	vl.stop(stopAnswers)
	calls.Wait(time.Until(answerBy))
	// Starts of lingering users' managers still waiting for a slot are
	// not made now.
	m.userMgrs.close()
	// Write what is still queued, a Lock or a PrepareForShutdown among
	// it, before the connection closes; a bus that is not reading does
	// not hold the exit up for long.
	if !m.signals().closeWithin(max(time.Until(by), 0)) {
		fmt.Fprintln(os.Stderr, "slinit-logind: exiting with D-Bus signals not yet written")
	} else {
		// Only now the name: the bus matches a subscription to its
		// signals by who owns it when they pass. From here on a call is
		// refused by the bus instead of lost, and one it had already
		// passed on was read before its answer to this.
		m.ending.release()
		within(time.Until(by), func() { _, _ = m.conn.ReleaseName(busName) })
	}
	// What is left of the time goes to the calls still not answered. A
	// session made now has no SessionNew; the next daemon has it.
	if !vl.answered(time.Until(by)) {
		fmt.Fprintln(os.Stderr, "slinit-logind: exiting with Varlink calls not yet answered")
	}
	if !calls.Wait(time.Until(by)) {
		fmt.Fprintln(os.Stderr, "slinit-logind: exiting with D-Bus session calls not yet answered")
	}
	// Close waits for a write in progress, which a bus that is not
	// reading never ends: then the exit closes the connection.
	within(time.Until(end), func() {
		m.stopWatchers()
		m.conn.Close()
	})
}

// within runs f and waits for it, at most d; f goes on after that.
func within(d time.Duration, f func()) bool {
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	timer := time.NewTimer(max(d, 0))
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}
