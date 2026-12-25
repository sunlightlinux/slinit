// The session in front of a seat without virtual terminals.
//
// Where there are VTs, the one in the foreground says which session is
// active (vt.go). A kernel built without them, or a container, has nobody
// to ask, and logind keeps count itself, as systemd and elogind do
// (seat_attach_session, session_activate): a session that opens on the seat
// comes to the front, ActivateSession brings another there, and when the
// one in front ends none is until then.
//
// Every session of such a seat used to be active at once, the greeter's
// beside the user's, while the seat had no ActiveSession when the VT of a
// container's host could be read.
package main

import (
	"os"
	"strings"
	"sync/atomic"
)

// seatFront is the id of the session in front of a seat0 without VTs, ""
// for none; nil until it is known (loadSeatFront), which counts every
// session as in front. Written with sessionMu held. Only seat0 is managed.
var seatFront atomic.Pointer[string]

// inFront reports whether session id, on a seat but on no VT, is in front.
func inFront(id string) bool {
	front := seatFront.Load()
	return front == nil || *front == id
}

// loadSeatFront takes over what the daemon before said, from the seat's
// record, or else the newest session. Called before anything is exported
// or written.
func loadSeatFront() {
	if seatHasVTs("seat0") {
		return
	}
	var last string
	open := map[string]bool{}
	for _, r := range loadSessionRecords() {
		if r.SeatID == "seat0" && r.VTNr == 0 {
			open[r.ID], last = true, r.ID
		}
	}
	b, _ := os.ReadFile(compatSeatFile("seat0"))
	for _, line := range strings.Split(string(b), "\n") {
		if id, ok := strings.CutPrefix(line, "ACTIVE="); ok && open[id] {
			last = id
		}
	}
	seatFront.Store(&last)
}

// bringToFront is ActivateSession on a seat without VTs.
func (m *manager) bringToFront(id string) {
	sessionMu.Lock()
	moved := !inFront(id) && fileExists(sessionFile(id))
	if moved {
		seatFront.Store(&id)
		m.refreshActiveLocked()
	}
	sessionMu.Unlock()
	if moved {
		m.syncDevicesToVT()
	}
}

// openedInFront puts a session just opened on a seat without VTs in front,
// and pauses the devices of the one that was. Called with sessionMu held.
func (m *manager) openedInFront(rec SessionRecord) {
	if rec.SeatID == "" || rec.VTNr != 0 || seatFront.Load() == nil {
		return
	}
	seatFront.Store(&rec.ID)
	// The signals to controllers wait for the bus: not under sessionMu.
	go m.syncDevicesToVT()
}

// endedInFront leaves nobody in front once session id has ended. Called
// with sessionMu held.
func endedInFront(id string) {
	if front := seatFront.Load(); front != nil && *front == id {
		none := ""
		seatFront.Store(&none)
	}
}

// stepFront is stepSession for a seat without VTs: the session opened
// after, or before, the one in front, wrapping round.
func stepFront(recs []SessionRecord, seat string, forward bool) (SessionRecord, bool) {
	var on []SessionRecord
	at := -1
	for _, r := range recs {
		if r.SeatID != seat || r.VTNr != 0 {
			continue
		}
		if inFront(r.ID) {
			at = len(on)
		}
		on = append(on, r)
	}
	if len(on) == 0 || len(on) == 1 && at == 0 {
		return SessionRecord{}, false
	}
	switch {
	case at < 0 && forward:
		at = 0
	case at < 0:
		at = len(on) - 1
	case forward:
		at = (at + 1) % len(on)
	default:
		at = (at + len(on) - 1) % len(on)
	}
	return on[at], true
}
