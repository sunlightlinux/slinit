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
// The devices handed out before are not recovered: the daemon's
// descriptors went with it. They are the compositor's, neither paused on
// a VT switch nor revoked, as after any restart so far. systemd keeps
// them in its service manager's descriptor store.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/godbus/dbus/v5"
)

// nameOwner is the process behind a bus name: its user, and its pidfd's
// inode, 0 where the kernel has none.
type nameOwner struct {
	uid   uint32
	pidfd uint64
}

// errNameGone says the bus daemon knows nobody by that name.
var errNameGone = errors.New("the name is not on the bus")

// busNameTimeout bounds the question busNameOwner asks.
const busNameTimeout = 10 * time.Second

// busNameOwner asks the bus daemon who has name. Any error but
// errNameGone means that it is not known. A variable for the tests.
var busNameOwner = func(m *manager, name string) (nameOwner, error) {
	if m.conn == nil {
		return nameOwner{}, errors.New("no bus connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), busNameTimeout)
	defer cancel()
	var creds map[string]dbus.Variant
	err := m.conn.Object("org.freedesktop.DBus", "/org/freedesktop/DBus").
		CallWithContext(ctx, "org.freedesktop.DBus.GetConnectionCredentials", 0, name).Store(&creds)
	var derr dbus.Error
	if errors.As(err, &derr) && derr.Name == "org.freedesktop.DBus.Error.NameHasNoOwner" {
		return nameOwner{}, errNameGone
	}
	if err != nil {
		return nameOwner{}, err
	}
	uid, ok1 := creds["UnixUserID"].Value().(uint32)
	pid, ok2 := creds["ProcessID"].Value().(uint32)
	if !ok1 || !ok2 {
		return nameOwner{}, errors.New("the bus daemon does not say whose the name is")
	}
	return nameOwner{uid: uid, pidfd: pidfdID(pid)}, nil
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
	if owner.pidfd == 0 {
		controller = ""
	}
	if rec.Controller == controller && rec.ControllerPIDFDID == owner.pidfd {
		return
	}
	rec.Controller, rec.ControllerPIDFDID = controller, owner.pidfd
	if err := writeJSONAtomic(sessionFile(id), rec); err != nil {
		m.dbgf("session %s: its controller will not survive a restart: %v", id, err)
	}
}

// adoptControllers gives control back to the controllers the last daemon
// recorded. A session whose controller has gone gets its type back, as it
// would have when the controller left. Called once, with the watch for
// names leaving the bus in place, so that none can leave unseen.
func (m *manager) adoptControllers() {
	for _, rec := range loadSessionRecords() {
		if rec.Controller == "" {
			continue
		}
		owner, err := busNameOwner(m, rec.Controller)
		if err != nil && !errors.Is(err, errNameGone) {
			m.dbgf("session %s: cannot tell whether %s is still its controller: %v", rec.ID, rec.Controller, err)
			continue
		}
		m.adoptController(rec.ID, rec.Controller, owner, err == nil)
	}
}

// adoptWait bounds the start's wait for adoptControllers: no login may
// wait long for a bus daemon that is slow to say who is who.
const adoptWait = 3 * time.Second

func waitAdopted(adopted <-chan struct{}, d time.Duration) {
	select {
	case <-adopted:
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
		m.restoreTypeLocked(id)
		return
	}
	if takeControl(id, controller, rec.VTNr, false) != nil {
		return
	}
	if rec.SeatID != "" {
		m.attachVT(controller, rec)
	}
	m.dbgf("session %s: %s is in control of it again", id, controller)
}

// hasController reports whether anyone controls the session.
func hasController(id string) bool {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	sd := devices[id]
	return sd != nil && sd.controlled
}
