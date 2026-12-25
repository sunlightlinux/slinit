// Session device delegation — the TakeControl / TakeDevice half of
// org.freedesktop.login1.Session.
//
// A Wayland compositor does not open /dev/dri/card0 itself. It asks
// logind to open the node and pass the descriptor back, because logind
// is what arbitrates DRM master between the sessions sharing a seat.
// Under X11 none of this matters — the X server runs privileged and
// opens the node directly — which is why gdm's Xorg greeter comes up on
// Sunlight while the Wayland one stalls after "Boot VGA GPU selected as
// primary".
//
// Previously TakeControl and ReleaseDevice were `return nil` and
// TakeDevice opened the node and deliberately leaked our copy of the
// descriptor. That leak is not cosmetic: while we hold an open DRM fd
// that was granted master, the next compositor to come along contends
// with a descriptor nobody can close. Devices are tracked per session
// here so every one of them has an owner and a release path.
package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// devKey identifies a device by the major:minor pair the client asked
// for, which is what ReleaseDevice and PauseDeviceComplete quote back.
type devKey struct {
	major uint32
	minor uint32
}

// sessionDevices holds the descriptors handed to one session's
// controller, plus whether anyone has claimed control at all.
type sessionDevices struct {
	controlled bool
	controller string // bus name of the caller that took control
	files      map[devKey]*os.File
	// ids says which device each of files is (deviceIdentity).
	ids map[devKey]uint64
	// paused marks the devices whose access is suspended because the
	// session is not in front: DRM master dropped, input revoked.
	paused map[devKey]bool
	// vtnr is the session's VT, 0 for none; vt is that VT, open while
	// this daemon holds it for the controller (vtcontrol.go).
	vtnr uint32
	vt   heldVT
}

// devNote is a PauseDevice or ResumeDevice signal owed to a controller.
// A resume carries a duplicate of the device's descriptor, so it stays
// valid until sent even if the device is released in the meantime.
type devNote struct {
	session, controller string
	member              string // "PauseDevice" or "ResumeDevice"
	key                 devKey
	fd                  *os.File
	// how is a PauseDevice's type: "" for "force", the session left
	// the front and the device is paused; "gone", the device is the
	// session's no longer.
	how string
}

var (
	devicesMu sync.Mutex
	devices   = map[string]*sessionDevices{} // session id -> devices
)

// takeControl marks the session as having an active controller. systemd
// allows exactly one; `force` lets a caller displace the incumbent.
// Refusing a second, non-forcing caller (System.Error.EBUSY, as in
// systemd) is what keeps two compositors from fighting over the same seat.
//
// controller is the caller's bus name. The device calls are refused to
// anyone else, as in systemd: a session's owner may run many processes, and
// only the one that took control may ask for its devices.
//
// A displaced controller is owed PauseDevice "gone" for each device it
// held, as systemd's session_set_controller sends
// (session_release_controller with notify).
//
// vtnr is the session's VT, 0 for none. It is recorded with the control:
// a TakeDevice sent right behind the TakeControl runs beside it, and one
// that found the control without the VT took the session for one with no
// VT, which is always in front, and handed a background session a live
// keyboard.
func takeControl(id, controller string, vtnr uint32, force bool) *dbus.Error {
	devicesMu.Lock()
	defer devicesMu.Unlock()

	// The controller asking again is told yes and keeps its devices, as
	// systemd's session_set_controller returns early for it; a forced
	// repeat used to close them under the running compositor.
	if sd := devices[id]; sd != nil && sd.controlled && sd.controller == controller {
		return nil
	}
	if sd := devices[id]; sd != nil && sd.controlled && !force {
		return errnoError(unix.EBUSY, "session "+id+" has a controller")
	}
	var notes []devNote
	if sd := devices[id]; sd != nil {
		// A forced take displaces the incumbent: its descriptors go
		// with it, or it would keep DRM master behind the new owner.
		if sd.controlled {
			for key := range sd.files {
				notes = append(notes, devNote{session: id, controller: sd.controller, member: "PauseDevice", key: key, how: "gone"})
			}
		}
		closeSessionDevicesLocked(id)
	}
	devices[id] = &sessionDevices{controlled: true, controller: controller, vtnr: vtnr, files: map[devKey]*os.File{}}
	queueDevNotesLocked(notes)
	return nil
}

// isController reports whether sender holds control of session id.
func isController(id, sender string) bool {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	sd := devices[id]
	return sd != nil && sd.controlled && sd.controller == sender
}

func errNotController() *dbus.Error {
	return dbus.NewError("org.freedesktop.login1.NotInControl",
		[]any{"You are not in control of this session"})
}

// dropController releases control of every session whose controller is
// the bus name that just went away, with the devices it was handed, and
// returns their ids. systemd-logind does the same when the controller's
// name leaves the bus (session_drop_controller): otherwise a compositor
// that dies keeps the session "taken", and every compositor started
// after it — KWin restarts itself — is refused with DeviceIsTaken.
func dropController(name string) []string {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	var ids []string
	for id, sd := range devices {
		if sd.controlled && sd.controller == name {
			closeSessionDevicesLocked(id)
			delete(devices, id)
			ids = append(ids, id)
		}
	}
	return ids
}

// releaseControl drops every descriptor the session was handed and
// releases DRM master with them, so the next compositor can claim it.
func releaseControl(id string) {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	closeSessionDevicesLocked(id)
	delete(devices, id)
}

// endControl is releaseControl for a session that has ended: nobody is
// logged in on its VT any more, so that goes to root.
func endControl(id string) {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	if sd := devices[id]; sd != nil {
		sd.vt.back = 0
	}
	closeSessionDevicesLocked(id)
	delete(devices, id)
	// Those of before a restart not given back yet.
	refuseReturnedLocked(func(d storedDevice) bool { return d.session == id })
}

func closeSessionDevicesLocked(id string) {
	sd := devices[id]
	if sd == nil {
		return
	}
	for key, f := range sd.files {
		dropAndClose(f)
		sd.forgetDeviceLocked(id, key)
		delete(sd.files, key)
		delete(sd.ids, key)
		delete(sd.paused, key)
	}
	if sd.vt.f != nil {
		// A greeter and the session started from it can share a VT,
		// each holding it for its controller. Only the last holder puts
		// it back; until then it stays the other session's, which gets
		// the tty's ownership back if this one had taken it over.
		if other := vtHolderLocked(id, sd.vtnr); other != nil {
			if vtOwnedBy(sd.vt.f, sd.vt.uid) {
				_ = chownVT(other.vt.f, other.vt.uid)
			}
			_ = sd.vt.f.Close()
		} else {
			restoreVT(sd.vt, sd.vtnr)
		}
		sd.vt = heldVT{}
	}
}

// vtHolderLocked is another session than id holding VT vtnr, or nil.
func vtHolderLocked(id string, vtnr uint32) *sessionDevices {
	for other, sd := range devices {
		if other != id && sd.vt.f != nil && sd.vtnr == vtnr {
			return sd
		}
	}
	return nil
}

// attachVT records the session's VT against its controller and, on a
// system with VTs, takes the VT for it. Failing to take it is logged, not
// returned: systemd fails TakeControl, but a compositor that worked before
// this daemon held VTs must not stop working because one cannot be held.
//
// take is prepareVT, or retakeVT for a controller from before a restart.
func (m *manager) attachVT(controller string, rec SessionRecord, take func(SessionRecord) (heldVT, error)) {
	id, vtnr := rec.ID, rec.VTNr
	devicesMu.Lock()
	defer devicesMu.Unlock()
	sd := devices[id]
	if sd == nil || !sd.controlled || sd.controller != controller {
		return
	}
	sd.vtnr = vtnr
	if !vtHandling || vtnr == 0 || sd.vt.f != nil {
		return
	}
	vt, err := take(rec)
	if err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: session %s: cannot take tty%d, VT switches will not pause its devices: %v\n", id, vtnr, err)
		return
	}
	sd.vt = vt
	m.dbgf("session %s: holding tty%d for its controller", id, vtnr)
}

// isEvdevNode reports whether path is an input event node, whose access
// is revoked while its session is in the background.
func isEvdevNode(path string) bool {
	return strings.HasPrefix(path, "/dev/input/event")
}

// isHidrawNode reports whether path is a hidraw node, revoked like an
// input event node.
func isHidrawNode(path string) bool {
	return strings.HasPrefix(path, "/dev/hidraw")
}

// eviocRevoke is EVIOCREVOKE, _IOW('E', 0x91, int), and hidiocRevoke
// HIDIOCREVOKE, _IOW('H', 0x0D, int) in linux/hidraw.h: every later
// operation on the descriptor fails, for good.
const (
	eviocRevoke  = 0x40044591
	hidiocRevoke = 0x4004480d
)

// revokeRequest returns the ioctl that revokes a descriptor of path, for
// the devices that are revoked rather than kept while paused.
func revokeRequest(path string) (uintptr, bool) {
	switch {
	case isEvdevNode(path):
		return eviocRevoke, true
	case isHidrawNode(path):
		return hidiocRevoke, true
	}
	return 0, false
}

// pauseDevice suspends one device's access: a DRM node keeps its
// descriptor but loses master, an input or hidraw node is revoked, as
// systemd's session_device_stop does. Other devices have nothing to
// suspend. hidraw was left live, so a background session could go on
// talking to a security key or a game pad while another user was in
// front.
func pauseDevice(f *os.File) {
	if isDRMNode(f.Name()) {
		_ = drmDropMaster(f.Fd())
	} else if req, ok := revokeRequest(f.Name()); ok {
		revokeFailed(req, revokeIoctl(f.Fd(), req))
	}
}

// revokeFailed says, once for the daemon's run and for each kind of
// device, that a revoke did not happen, as systemd warns once: the
// descriptor the session holds stays live. EINVAL is a kernel without
// the ioctl (HIDIOCREVOKE is the younger of the two by years). A device
// that has gone (ENODEV) has nothing left to revoke.
func revokeFailed(req uintptr, err error) {
	if err == nil || errors.Is(err, unix.ENODEV) {
		return
	}
	once, name, kind := &evdevRevokeWarn, "EVIOCREVOKE", "input"
	if req == hidiocRevoke {
		once, name, kind = &hidrawRevokeWarn, "HIDIOCREVOKE", "hidraw"
	}
	once.Do(func() {
		if errors.Is(err, unix.EINVAL) {
			fmt.Fprintf(os.Stderr, "slinit-logind: the kernel has no %s: %s devices are not revoked when a session is paused or lets go of them, and stay readable by whoever held them\n", name, kind)
			return
		}
		fmt.Fprintf(os.Stderr, "slinit-logind: %s failed, the %s device is not revoked and stays readable by whoever held it (further failures are not logged): %v\n", name, kind, err)
	})
}

// revokeIoctl issues EVIOCREVOKE or HIDIOCREVOKE; a variable so the
// tests can watch.
var revokeIoctl = func(fd, req uintptr) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, fd, req, 0); errno != 0 {
		return errno
	}
	return nil
}

// evdevRevokeWarn and hidrawRevokeWarn make a failed revoke one line
// for the daemon's run.
var evdevRevokeWarn, hidrawRevokeWarn sync.Once

// pauseDevicesLocked pauses every device of the session not paused yet
// and returns the PauseDevice signals owed. "force", as systemd sends on
// a VT switch: the device is already paused, there is nothing to wait for.
func pauseDevicesLocked(id string, sd *sessionDevices) []devNote {
	var notes []devNote
	for key, f := range sd.files {
		if sd.paused[key] {
			continue
		}
		pauseDevice(f)
		if sd.paused == nil {
			sd.paused = map[devKey]bool{}
		}
		sd.paused[key] = true
		if sd.controlled {
			notes = append(notes, devNote{session: id, controller: sd.controller, member: "PauseDevice", key: key})
		}
	}
	return notes
}

// resumeDevicesLocked gives a session back the devices it was paused
// out of and returns the ResumeDevice signals owed. A revoked input or
// hidraw node cannot be revived, so it is reopened and the new
// descriptor handed over. A device that cannot be resumed — another holder still has DRM
// master — stays paused for the next switch to retry. One that was
// unplugged meanwhile leaves the session instead: its node may be another
// device's by now.
func resumeDevicesLocked(id string, sd *sessionDevices) []devNote {
	var notes []devNote
	for key, f := range sd.files {
		if !sd.paused[key] {
			continue
		}
		if sd.deviceGone(key) {
			dropDeviceLocked(id, sd, key)
			continue
		}
		switch {
		case isDRMNode(f.Name()):
			if err := drmSetMaster(f.Fd()); err != nil {
				continue
			}
		case isEvdevNode(f.Name()) || isHidrawNode(f.Name()):
			g, err := openDevice(f.Name())
			if err != nil {
				continue
			}
			if sd.deviceGone(key) { // replaced while it was opened
				_ = g.Close()
				dropDeviceLocked(id, sd, key)
				continue
			}
			_ = f.Close()
			sd.files[key] = g
			sd.saveDeviceLocked(id, key) // the old one is revoked
			f = g
		}
		delete(sd.paused, key)
		if !sd.controlled {
			continue
		}
		dup, err := dupFile(f)
		if err != nil {
			continue
		}
		notes = append(notes, devNote{session: id, controller: sd.controller, member: "ResumeDevice", key: key, fd: dup})
	}
	return notes
}

func dupFile(f *os.File) (*os.File, error) {
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

// vtIsFront reports whether session id, on vtnr, is the one in front. As in
// sessionIsActive, one on a seat whose foreground is unknown counts as in
// front. (A session without a seat gets no devices.)
func vtIsFront(id string, vtnr uint32) bool {
	if vtnr == 0 {
		return inFront(id)
	}
	vt := currentVT.Load()
	return vt == 0 || vtnr == vt
}

// syncDevicesToVT pauses the devices of every session that is no longer
// in front and resumes those of the one that now is — seat_set_active's
// half of a VT switch. Called whenever the foreground VT may have
// changed, also when it reads as it did before (foregroundVTSeen).
//
// Every session leaving the front is paused before any is resumed: a
// card has one DRM master, and the session arriving would wait out
// drmSetMaster's retries for a session not paused yet, and stay paused.
func (m *manager) syncDevicesToVT() {
	devicesMu.Lock()
	// leaveVT pauses a session and lets the kernel switch under this
	// lock, so the VT read here is the one its work left. One that is
	// not the VT this pass is for was switched to since, which wakes
	// the watcher again; resuming the session just paused, to pause it
	// once more then, would take the card from the one arriving.
	if vtHandling {
		if vt, ok := readForegroundVT(); ok && vt != currentVT.Load() {
			devicesMu.Unlock()
			return
		}
	}
	for id, sd := range devices {
		if !vtIsFront(id, sd.vtnr) {
			queueDevNotesLocked(pauseDevicesLocked(id, sd))
		}
	}
	for id, sd := range devices {
		if vtIsFront(id, sd.vtnr) {
			queueDevNotesLocked(resumeDevicesLocked(id, sd))
		}
	}
	devicesMu.Unlock()
	m.sendDevNotes()
}

// readForegroundVT is readActiveVT; a variable for the tests.
var readForegroundVT = readActiveVT

// The notes owed to controllers go out in the order the devices changed.
// They are queued under devicesMu, with the change, and sent by one
// goroutine at a time, which takes devNotesMu only: devicesMu is held
// while the kernel switches the VT, and drawing a text console on a
// panel takes it a quarter of a second. The compositor left behind heard
// only then that its card was paused, and went on drawing on it.
//
// Two goroutines handle a VT switch, leaveVT's and the watcher's; each used to send its own notes after letting go of the
// lock, so on a quick switch away and back ResumeDevice could leave
// before the PauseDevice it answers, and the compositor in front then
// believed its devices paused. A send also waits for the bus, for as
// long as the bus daemon does not read, and leaveVT with it: the next
// request of the kernel to leave a VT was then not answered, and the
// machine stuck on that VT.
var (
	// devNotesMu guards the queue. Taken after devicesMu, never before
	// it.
	devNotesMu sync.Mutex
	// devNotes are the notes not sent yet, oldest first, and
	// devNotesSending says a goroutine is sending them.
	devNotes        []devNote
	devNotesSending bool
	// devNotesHeld keeps them back (holdDevNotes).
	devNotesHeld bool
	// devNotesSent is closed when that goroutine is done.
	devNotesSent chan struct{}
	// spawnDevNotes runs the sender; a variable so the tests can send
	// before they look.
	spawnDevNotes = func(f func()) { go f() }
)

// devNotesKeep is how many notes wait for one device of a controller. A
// bus that is not reading would otherwise collect them, descriptors
// included, for as long as someone switches VTs; the last two are the
// state the device is in and the one before.
const devNotesKeep = 2

// queueDevNotesLocked adds notes to the queue. Called with devicesMu held;
// sendDevNotes follows.
func queueDevNotesLocked(notes []devNote) {
	devNotesMu.Lock()
	defer devNotesMu.Unlock()
	for _, n := range notes {
		same, oldest := 0, -1
		for i, o := range devNotes {
			if o.session == n.session && o.controller == n.controller && o.key == n.key {
				if same++; oldest < 0 {
					oldest = i
				}
			}
		}
		if same >= devNotesKeep {
			if f := devNotes[oldest].fd; f != nil {
				_ = f.Close()
			}
			devNotes = slices.Delete(devNotes, oldest, oldest+1)
		}
		devNotes = append(devNotes, n)
	}
}

// forgetDevNotesLocked drops what waits for one device of a controller.
func forgetDevNotesLocked(id, controller string, key devKey) {
	devNotesMu.Lock()
	defer devNotesMu.Unlock()
	devNotes = slices.DeleteFunc(devNotes, func(n devNote) bool {
		if n.session != id || n.controller != controller || n.key != key {
			return false
		}
		if n.fd != nil {
			_ = n.fd.Close()
		}
		return true
	})
}

// sendDevNoteFunc delivers one note; a variable so the tests can watch.
var sendDevNoteFunc = (*manager).sendDevNote

// sendDevNotes has the queued notes sent, without waiting for them.
// It may be called with devicesMu held.
func (m *manager) sendDevNotes() {
	devNotesMu.Lock()
	start := len(devNotes) > 0 && !devNotesSending && !devNotesHeld
	if start {
		devNotesSending, devNotesSent = true, make(chan struct{})
	}
	devNotesMu.Unlock()
	if start {
		spawnDevNotes(m.drainDevNotes)
	}
}

// holdDevNotes keeps the notes in the queue, or no longer. Clients take a
// signal for the daemon's by who owns its bus name when it comes, so what
// the start of a daemon finds to tell waits until it has the name.
func holdDevNotes(hold bool) {
	devNotesMu.Lock()
	devNotesHeld = hold
	devNotesMu.Unlock()
}

// flushDevNotes has the queued notes sent and waits until they are. Only
// for a D-Bus method whose reply must not overtake them: a compositor
// releasing a device and taking it again would take a late "gone" for the
// second hold. The reply goes the same way, so it waits for the same bus.
func (m *manager) flushDevNotes() {
	m.sendDevNotes()
	for {
		devNotesMu.Lock()
		sent := devNotesSent
		busy := devNotesSending
		devNotesMu.Unlock()
		if !busy {
			return
		}
		<-sent
	}
}

func (m *manager) drainDevNotes() {
	for {
		devNotesMu.Lock()
		if len(devNotes) == 0 {
			devNotesSending = false
			close(devNotesSent)
			devNotesMu.Unlock()
			return
		}
		n := devNotes[0]
		devNotes = slices.Delete(devNotes, 0, 1)
		devNotesMu.Unlock()
		if err := sendDevNoteFunc(m, n); err != nil {
			m.dbgf("session %s: %s %d:%d to %s: %v", n.session, n.member, n.key.major, n.key.minor, n.controller, err)
		}
		if n.fd != nil {
			_ = n.fd.Close()
		}
	}
}

// sendDevNote emits the signal to the controller alone. A broadcast
// would hand a resumed input descriptor — a keyboard — to every client
// on the bus that listens for it.
func (m *manager) sendDevNote(n devNote) error {
	if m.conn == nil {
		return nil
	}
	return m.conn.Send(devNoteMessage(n), nil).Err
}

func devNoteMessage(n devNote) *dbus.Message {
	var body []any
	switch {
	case n.member == "ResumeDevice":
		body = []any{n.key.major, n.key.minor, dbus.UnixFD(n.fd.Fd())}
	case n.how != "":
		body = []any{n.key.major, n.key.minor, n.how}
	default:
		body = []any{n.key.major, n.key.minor, "force"}
	}
	return &dbus.Message{
		Type: dbus.TypeSignal,
		Headers: map[dbus.HeaderField]dbus.Variant{
			dbus.FieldPath:        dbus.MakeVariant(sessionPath(n.session)),
			dbus.FieldInterface:   dbus.MakeVariant(sessionIface),
			dbus.FieldMember:      dbus.MakeVariant(n.member),
			dbus.FieldDestination: dbus.MakeVariant(n.controller),
			dbus.FieldSignature:   dbus.MakeVariant(dbus.SignatureOf(body...)),
		},
		Body: body,
	}
}

// dropAndClose stops a device and closes our descriptor of it, as
// systemd's session_device_free: a DRM node loses master, an input or
// hidraw node is revoked. The controller has a copy of the descriptor,
// and ours is the only handle on it: closed unrevoked, the copy would
// go on reading the keyboard with nothing left to pause it, whoever
// sat down at the seat next.
func dropAndClose(f *os.File) {
	pauseDevice(f)
	_ = f.Close()
}

// takeDevice opens major:minor for the session and returns the
// descriptor to hand over the bus, together with the `inactive` flag
// systemd's protocol carries.
//
// The opened *os.File stays open on our side on purpose: logind is
// expected to retain its own copy so it can drop master or revoke access
// on a VT switch. The copy is registered against the session so
// ReleaseDevice and ReleaseControl can close it. The reply carries a
// replyFD of it, taken under devicesMu, so a ReleaseDevice that closes
// ours before godbus has sent the reply cannot close the reply's too.
//
// A session that is not in front gets its device paused from the start
// and is told so with inactive=true, as in systemd: claiming DRM master
// for it would take the screen from the session that is in front.
//
// Only the session's controller gets one, checked under devicesMu with
// the rest: control can go between the call arriving and this, with the
// session ending, its controller letting go or being displaced. The
// device was then recorded all the same, for a session that was gone or
// had no controller, and nothing closed it: the daemon's copy of a card
// keeps DRM master, and no compositor started later could draw.
func takeDevice(id, controller string, major, minor uint32) (dbus.UnixFD, bool, *dbus.Error) {
	key := devKey{major, minor}
	ident, _ := deviceIdentity(key)
	path, err := devPathForMajorMinor(major, minor)
	if err != nil {
		// systemd's session_device_verify answers ENODEV.
		return 0, false, dbus.NewError("System.Error.ENODEV",
			[]any{fmt.Sprintf("%d:%d: %v", major, minor, err)})
	}

	devicesMu.Lock()
	defer devicesMu.Unlock()

	sd := devices[id]
	if sd == nil || !sd.controlled || sd.controller != controller {
		return 0, false, errNotController()
	}
	if sd.deviceGone(key) {
		// The one held was unplugged and this is its successor. The
		// controller is not told "gone": it would take that for the
		// device it is being handed.
		dropDeviceLocked(id, sd, key)
		forgetDevNotesLocked(id, controller, key)
	}
	if _, ok := sd.files[key]; ok {
		// A device the session already holds is refused, as systemd
		// refuses it: ReleaseDevice is not counted, so a second copy
		// handed out here would be released by the first ReleaseDevice.
		// A caller that wants two descriptors dup()s its own.
		return 0, false, dbus.NewError("org.freedesktop.login1.DeviceIsTaken",
			[]any{"Device already taken"})
	}

	f, err := openDevice(path)
	if err != nil {
		return 0, false, errnoError(err, path)
	}
	if now, _ := deviceIdentity(key); now != ident {
		_ = f.Close() // unplugged, and perhaps replaced, meanwhile
		return 0, false, errnoError(unix.ENODEV, path)
	}

	inactive := !vtIsFront(id, sd.vtnr)
	if inactive {
		pauseDevice(f)
	} else if isDRMNode(path) {
		// Claim master explicitly. The open above may already have
		// been granted it implicitly (kernel gives master to the
		// first opener), but that depends on who else has the node
		// open and is exactly the race elogind retries around.
		if err := drmSetMaster(f.Fd()); err != nil {
			_ = f.Close()
			return 0, false, errnoError(err, path+": drm set-master")
		}
	}
	// Last, so that no failure follows it: the reply owns it from here.
	fd, err := replyFD(f)
	if err != nil {
		dropAndClose(f)
		return 0, false, replyFDError(err, path)
	}
	if inactive {
		if sd.paused == nil {
			sd.paused = map[devKey]bool{}
		}
		sd.paused[key] = true
	}
	sd.files[key] = f
	if ident != 0 {
		if sd.ids == nil {
			sd.ids = map[devKey]uint64{}
		}
		sd.ids[key] = ident
	}
	sd.saveDeviceLocked(id, key)
	// A "gone" still waiting is about an earlier hold of the device.
	forgetDevNotesLocked(id, controller, key)
	return fd, inactive, nil
}

// devicePaused reports whether the session holds the device paused.
func devicePaused(id string, key devKey) bool {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	sd := devices[id]
	return sd != nil && sd.paused[key]
}

// releaseDevice closes our copy of one device, dropping DRM master with
// it. The client keeps its own dup until it closes that itself. The
// controller, the only one who may, is owed PauseDevice "gone" for it, as
// systemd sends whenever a device leaves a session that has one.
func releaseDevice(id, controller string, major, minor uint32) *dbus.Error {
	devicesMu.Lock()
	defer devicesMu.Unlock()

	sd := devices[id]
	if sd == nil || !sd.controlled || sd.controller != controller {
		return errNotController()
	}
	if _, ok := sd.files[devKey{major, minor}]; !ok {
		return errDeviceNotTaken()
	}
	dropDeviceLocked(id, sd, devKey{major, minor})
	return nil
}

func errDeviceNotTaken() *dbus.Error {
	return dbus.NewError("org.freedesktop.login1.DeviceNotTaken", []any{"Device not taken"})
}

// holdsDevice reports whether controller is in control of the session, and
// whether the session holds the device.
func holdsDevice(id, controller string, key devKey) *dbus.Error {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	sd := devices[id]
	if sd == nil || !sd.controlled || sd.controller != controller {
		return errNotController()
	}
	if _, ok := sd.files[key]; !ok {
		return errDeviceNotTaken()
	}
	return nil
}

// dropDeviceLocked lets go of one device of a session, if it holds it,
// and queues the "gone" owed to its controller.
func dropDeviceLocked(id string, sd *sessionDevices, key devKey) {
	f, ok := sd.files[key]
	if !ok {
		return
	}
	dropAndClose(f)
	sd.forgetDeviceLocked(id, key)
	delete(sd.files, key)
	delete(sd.ids, key)
	delete(sd.paused, key)
	queueDevNotesLocked([]devNote{{session: id, controller: sd.controller, member: "PauseDevice", key: key, how: "gone"}})
}

// vanishedName returns the unique bus name a NameOwnerChanged signal
// reports gone — a name with an old owner and no new one — or "".
// Well-known names change hands; only a unique name leaving means its
// connection, and so the process behind it, is gone.
func vanishedName(sig *dbus.Signal) string {
	if sig == nil || sig.Name != "org.freedesktop.DBus.NameOwnerChanged" || len(sig.Body) != 3 {
		return ""
	}
	name, ok1 := sig.Body[0].(string)
	newOwner, ok2 := sig.Body[2].(string)
	if !ok1 || !ok2 || newOwner != "" || len(name) == 0 || name[0] != ':' {
		return ""
	}
	return name
}

// watchControllers releases a session's control when its controller
// leaves the bus. It runs for the life of the daemon. ready is closed
// once the controllers of before a restart are back (adoptControllers).
func (m *manager) watchControllers(ready chan<- struct{}) {
	adopted := sync.OnceFunc(func() { close(ready) })
	defer adopted()
	if err := m.conn.AddMatchSignal(
		dbus.WithMatchObjectPath("/org/freedesktop/DBus"),
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
	); err != nil {
		fmt.Fprintf(os.Stderr, "slinit-logind: cannot watch bus names, a dead compositor will keep its session taken: %v\n", err)
		m.settleReturned()
		return
	}
	ch := make(chan *dbus.Signal, 64)
	m.conn.Signal(ch)
	// Those of before a restart, now that one leaving is heard.
	m.adoptControllers()
	adopted()
	for sig := range ch {
		if name := vanishedName(sig); name != "" {
			m.controllerLeft(name)
		}
	}
}

// controlDropped runs once a session's controller is gone and before its
// type is restored; a seam for the tests of that window.
var controlDropped = func(id string) {}

// controllerLeft releases the control the bus name held, as
// ReleaseControl would.
// The drop and the type's restore happen under sessionMu together (the
// lock order is sessionMu, then devicesMu, as in endSession).
func (m *manager) controllerLeft(name string) {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	for _, id := range dropController(name) {
		m.dbgf("session %s: controller %s left the bus, control released", id, name)
		controlDropped(id)
		m.restoreTypeLocked(id)
	}
}
