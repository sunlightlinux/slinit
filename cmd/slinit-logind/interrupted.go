package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/godbus/dbus/v5"
)

// A PrepareForSleep(true) or PrepareForShutdown(true) whose daemon ended
// before it could say how it went.
//
// Clients act on the first signal and undo it on the second: NetworkManager
// takes the network down and brings it back, players pause and go on. The
// second comes from the goroutine that runs the operation, so a daemon that
// died or was restarted in between, waiting for the delay locks say, left
// them waiting for good, the network off until somebody suspended the
// machine once more.
//
// So what is announced is noted under stateRoot until it is withdrawn, and
// a daemon that finds a note withdraws it. The operation is over by then:
// a sleep ended with the daemon that ran it or with the resume, and PID 1
// starts nobody on its way down. A shutdown PID 1 still has scheduled is
// announced again at its time (rearmScheduledFromPID1).

// The notes, by the operation.
const (
	sleepNote    = "preparing-for-sleep"
	shutdownNote = "preparing-for-shutdown"
)

func notePath(note string) string { return filepath.Join(stateRoot, note) }

// noteAnnounced keeps the note while the operation is announced. Best
// effort: without it a restart is as it was before. Called with the lock
// the announcement is made under.
func noteAnnounced(note string, preparing bool) {
	if !preparing {
		_ = os.Remove(notePath(note))
		return
	}
	if f, err := os.OpenFile(notePath(note), os.O_WRONLY|os.O_CREATE, 0o644); err == nil {
		_ = f.Close()
	}
}

// withdrawInterrupted withdraws what the daemon before announced and did
// not finish. Called once this one has the bus name, by which clients know
// whose signals to take. An operation begun since has announced itself, and
// its own end withdraws it.
func (m *manager) withdrawInterrupted() {
	m.mu.Lock()
	if !m.sleeping && !m.preparingForSleep && fileExists(notePath(sleepNote)) {
		fmt.Fprintln(os.Stderr, "slinit-logind: a sleep was under way when the last slinit-logind ended; withdrawing PrepareForSleep")
		noteAnnounced(sleepNote, false)
		m.sendPrepareForSleep(false)
	}
	m.mu.Unlock()

	// As every announcement of a shutdown, under sched.mu.
	m.sched.mu.Lock()
	defer m.sched.mu.Unlock()
	if preparing, _ := m.preparingForShutdownNow(); !preparing && fileExists(notePath(shutdownNote)) {
		fmt.Fprintln(os.Stderr, "slinit-logind: a shutdown was announced when the last slinit-logind ended; withdrawing PrepareForShutdown")
		m.announceShutdown(false, "")
	}
}

// sendPrepareForSleep queues PrepareForSleep and the property's change.
func (m *manager) sendPrepareForSleep(preparing bool) *sentTicket {
	return m.emitCritical("sleep", preparing,
		busSignal{dbus.ObjectPath(objPath), iface + ".PrepareForSleep", []any{preparing}},
		busSignal{dbus.ObjectPath(objPath),
			"org.freedesktop.DBus.Properties.PropertiesChanged",
			[]any{iface,
				map[string]dbus.Variant{"PreparingForSleep": dbus.MakeVariant(preparing)},
				[]string{}}})
}
