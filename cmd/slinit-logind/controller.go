// The controller of a session over a restart of the daemon.
//
// Who is in control was known to the running daemon alone. After a crash,
// or an upgrade that restarts the service, the compositor still on the
// screen was nobody: its TakeDevice for a keyboard plugged in later was
// refused NotInControl, for good, since compositors take control once, at
// their start. Its VT was nobody's either: the kernel signals a switch to
// the process that set the VT up, finds it gone, and puts the VT back in
// text mode with its keyboard on, under the running compositor.
//
// So the session's record names its controller, as systemd's does
// (CONTROLLER=), and a daemon that starts gives control back to it, with
// the VT, when that is certain: the name is on the bus, the process
// behind it is the one that took control, and its user may have it. A bus
// name alone will not do; a restarted bus daemon counts from :1.0 again.
//
// The devices handed out before come back with it, where the service
// manager kept the daemon's descriptors of them (fdstore.go).
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// askBusDaemon asks the bus daemon about the connection name, within
// busNameTimeout: a question it never answers would keep the method that
// asked, and its caller, waiting for good.
func askBusDaemon(conn *dbus.Conn, method, name string, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), busNameTimeout)
	defer cancel()
	return conn.BusObject().CallWithContext(ctx, "org.freedesktop.DBus."+method, 0, name).Store(out)
}

// nameOwner is the process behind a bus name: its user, and its pidfd's
// inode, 0 where the kernel has none.
type nameOwner struct {
	uid   uint32
	pidfd uint64
}

// errNameGone says the bus daemon knows nobody by that name.
var errNameGone = errors.New("the name is not on the bus")

// busNameTimeout bounds the question busNameOwner asks for a TakeControl
// and those about a caller's uid and pid (a variable for the tests), and
// adoptAsk each of the two tries adoptControllers makes, which must be
// over before adoptWait is.
var busNameTimeout = 10 * time.Second

const adoptAsk = 1200 * time.Millisecond

// busNameOwner asks the bus daemon who has name. Any error but
// errNameGone means that it is not known, within timeout. A variable for
// the tests.
var busNameOwner = func(m *manager, name string, timeout time.Duration) (nameOwner, error) {
	if m.conn == nil {
		return nameOwner{}, errors.New("no bus connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	creds, err := dbusservice.ConnectionCredentials(ctx, m.conn, name)
	var derr dbus.Error
	if errors.As(err, &derr) && derr.Name == "org.freedesktop.DBus.Error.NameHasNoOwner" {
		return nameOwner{}, errNameGone
	}
	if err != nil {
		return nameOwner{}, err
	}
	defer creds.Close()
	if !creds.HasUID || !creds.HasPID && creds.ProcessFD < 0 {
		return nameOwner{}, errors.New("the bus daemon does not say whose the name is")
	}
	owner := nameOwner{uid: creds.UID}
	if creds.ProcessFD >= 0 {
		owner.pidfd = pidfdInode(creds.ProcessFD)
	} else {
		owner.pidfd = pidfdID(creds.PID)
	}
	return owner, nil
}

// rememberController writes the session's controller to its record. One
// whose process cannot be named is left out: it could not be recognised.
func (m *manager) rememberController(id, controller string, owner nameOwner) {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	var rec SessionRecord
	if !isController(id, controller) || !readJSON(sessionFile(id), &rec) {
		return // displaced, or the session ended, meanwhile
	}
	var back uint32
	if owner.pidfd == 0 {
		controller = ""
	} else {
		back = vtGoesBackTo(id)
	}
	if rec.Controller == controller && rec.ControllerPIDFDID == owner.pidfd && rec.VTBack == back {
		return
	}
	rec.Controller, rec.ControllerPIDFDID, rec.VTBack = controller, owner.pidfd, back
	if err := writeJSONAtomic(sessionFile(id), rec); err != nil {
		m.dbgf("session %s: its controller will not survive a restart: %v", id, err)
	}
}

// adoptControllers gives control back to the controllers the last daemon
// recorded. A session whose controller has gone gets its type back, as it
// would have when the controller left. Called once, with the watch for
// names leaving the bus in place, so that none can leave unseen.
//
// All are asked about at once, and again after one lost answer: the start
// waits for this (waitAdopted), and one session must not cost another its
// controller. They are adopted in the order of their records, though: a
// greeter and the session started from it can share a VT, and the last to
// be given it, the session, has to own it.
//
// One whose devices came back from the store is asked about a third time,
// for longer, after the others: left without its controller, it would
// lose them.
func (m *manager) adoptControllers() {
	recs := loadSessionRecords()
	adopt := make([]func(), len(recs))
	late := make([]bool, len(recs))
	defer m.settleReturned()
	var wg sync.WaitGroup
	for i, rec := range recs {
		if rec.Controller == "" {
			continue
		}
		wg.Go(func() {
			owner, err := busNameOwner(m, rec.Controller, adoptAsk)
			if err != nil && !errors.Is(err, errNameGone) {
				owner, err = busNameOwner(m, rec.Controller, adoptAsk)
			}
			if err != nil && !errors.Is(err, errNameGone) {
				if late[i] = hasReturned(rec.ID); !late[i] {
					sayUnknownController(rec, err)
				}
				return
			}
			adopt[i] = func() { m.adoptController(rec.ID, rec.Controller, owner, err == nil) }
		})
	}
	wg.Wait()
	for _, f := range adopt {
		if f != nil {
			f()
		}
	}
	for i, rec := range recs {
		if !late[i] || m.ending.begun() || m.conn != nil && m.conn.Context().Err() != nil {
			continue
		}
		owner, err := busNameOwner(m, rec.Controller, busNameTimeout)
		if err != nil && !errors.Is(err, errNameGone) {
			sayUnknownController(rec, err)
			continue
		}
		m.adoptController(rec.ID, rec.Controller, owner, err == nil)
	}
}

func sayUnknownController(rec SessionRecord, err error) {
	fmt.Fprintf(os.Stderr, "slinit-logind: session %s: cannot tell whether %s is still its controller: %v\n", rec.ID, rec.Controller, err)
}

// adoptWait bounds the start's wait for adoptControllers: no login may
// wait long for a bus daemon that is slow to say who is who.
const adoptWait = 3 * time.Second

func waitAdopted(adopted, stopping <-chan struct{}, d time.Duration) {
	select {
	case <-adopted:
	case <-stopping:
	case <-time.After(d):
		fmt.Fprintf(os.Stderr, "slinit-logind: the sessions' controllers are not known after %s; going on without waiting\n", d)
	}
}

func (m *manager) adoptController(id, controller string, owner nameOwner, there bool) {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	// The session may have ended, or someone may have taken control of
	// it, while the bus daemon was asked.
	var rec SessionRecord
	if !readJSON(sessionFile(id), &rec) || rec.Controller != controller || hasController(id) {
		return
	}
	if !there || owner.pidfd == 0 || owner.pidfd != rec.ControllerPIDFDID ||
		(owner.uid != 0 && owner.uid != rec.UserID) {
		m.dbgf("session %s: its controller %s is gone", id, controller)
		restoreLeftVT(rec, rec.VTBack)
		m.restoreTypeLocked(id)
		return
	}
	if takeControl(id, controller, rec.VTNr, false) != nil {
		return
	}
	if rec.SeatID != "" {
		m.attachVT(controller, rec, retakeVT)
	}
	giveBackDevices(id, controller)
	m.dbgf("session %s: %s is in control of it again", id, controller)
}

// requestName takes the daemon's bus name, once the controllers are back
// or have been waited for long enough. A compositor in control from before
// a restart is then in control before it can call: its TakeDevice would be
// refused otherwise.
func (m *manager) requestName(adopted <-chan struct{}) (dbus.RequestNameReply, error) {
	waitAdopted(adopted, m.ending.channel(), adoptWait)
	if m.ending.begun() {
		return 0, errStopping
	}
	// RequestNameFlagReplaceExisting makes us take over from elogind on a
	// running system without requiring elogind to release the name first.
	reply, err := m.conn.RequestName(busName,
		dbus.NameFlagAllowReplacement|dbus.NameFlagReplaceExisting)
	if m.ending.released() {
		// Won after the stop had let go of it, perhaps. If it has not
		// yet, it will, and its last signals still need the name.
		if err == nil {
			_, _ = m.conn.ReleaseName(busName)
		}
		return 0, errStopping
	}
	return reply, err
}

// startWatches starts what follows the world for the life of the daemon:
// the foreground VT, the controllers on the bus, the devices. adopted is
// closed once the controllers of before a restart are back.
func (m *manager) startWatches() (adopted <-chan struct{}) {
	ready := make(chan struct{})
	m.watches.Go(m.watchActiveVT)
	m.watches.Go(func() { m.watchControllers(ready) })
	m.watches.Go(m.watchUevents)
	return ready
}

// vtGoesBackTo is heldVT.back of the session's VT.
func vtGoesBackTo(id string) uint32 {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	if sd := devices[id]; sd != nil {
		return sd.vt.back
	}
	return 0
}

// hasController reports whether anyone controls the session.
func hasController(id string) bool {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	sd := devices[id]
	return sd != nil && sd.controlled
}
