package main

import (
	"fmt"
	"os"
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

// answeredCalls are the D-Bus methods a stop waits for, the ones a login
// or a logout hangs on. Not others: one may be waiting for a password, or
// for the machine to wake.
func answeredCalls() *dbusservice.CallTracker {
	return dbusservice.TrackCalls("CreateSession", "CreateSessionWithPIDFD", "ReleaseSession")
}

// stop ends the daemon's work in order, within stopTotal. Calls that were
// read are answered first: nobody makes them again, and a login whose
// answer is lost fails.
func (m *manager) stop(vl *varlinkServer, calls *dbusservice.CallTracker) {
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
