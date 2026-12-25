// The devices of the sessions over a restart of the daemon.
//
// The descriptors TakeDevice hands out are revoked, or lose DRM master,
// through the daemon's own copies. These went with the daemon: after a
// crash, or an upgrade that restarts the service, a session sent to the
// background kept its keyboards, and so did one that ended.
//
// So each copy is also kept in the service manager's descriptor store
// (file-descriptor-store-max in slinit-service(5),
// FileDescriptorStoreMax= in systemd), as systemd-logind does. The
// manager passes them to the next daemon, which gives each back to its
// session once the session's controller is in control again
// (controller.go), and stops and closes the others. Without a store, or
// with no $NOTIFY_SOCKET, nothing is kept, as before 4.22.0.
//
// A descriptor's name says what it is, but is not trusted: the descriptor
// has to be that device, and the session's record has to name the same
// controller.
package main

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/sys/unix"
)

// maxStoredDevices bounds what the daemon keeps in the store. A device
// over it works as ever, but is not known after a restart.
const maxStoredDevices = 256

// storedDevice is a device's descriptor and what its name says of it.
type storedDevice struct {
	name       string
	session    string
	controller string
	key        devKey
	ident      uint64 // deviceIdentity when it was taken
	file       *os.File
}

// deviceFDName is the name a session's device has in the store, "" if it
// cannot have one. A name there has no ':'; every unique bus name starts
// with one.
func deviceFDName(session, controller string, key devKey, ident uint64) string {
	owner, ok := strings.CutPrefix(controller, ":")
	if !ok || owner == "" || len(owner) > 100 || !validSessionID(session) ||
		strings.ContainsFunc(owner, func(r rune) bool { return r <= ' ' || r > '~' || r == ':' || r == '/' }) {
		return ""
	}
	return fmt.Sprintf("device/%s/%d/%d/%d/%s", session, key.major, key.minor, ident, owner)
}

// parseDeviceFDName is the reverse of deviceFDName. Only a name that it
// would make is one.
func parseDeviceFDName(name string) (d storedDevice, ok bool) {
	p := strings.Split(name, "/")
	if len(p) != 6 || p[0] != "device" {
		return d, false
	}
	major, err1 := strconv.ParseUint(p[2], 10, 32)
	minor, err2 := strconv.ParseUint(p[3], 10, 32)
	ident, err3 := strconv.ParseUint(p[4], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return d, false
	}
	d = storedDevice{name: name, session: p[1], controller: ":" + p[5],
		key: devKey{uint32(major), uint32(minor)}, ident: ident}
	return d, deviceFDName(d.session, d.controller, d.key, d.ident) == name
}

// deviceStore is the daemon's side of the store. Nothing here waits for
// the service manager: a message its socket has no room for is sent by a
// goroutine, in order with those behind it. A nil one keeps nothing.
type deviceStore struct {
	mu     sync.Mutex
	addr   unix.Sockaddr
	sock   int
	stored map[string]bool // the names asked to be kept
	// queue is what could not be sent at once; sending says that a
	// goroutine is at it.
	queue   []storeMsg
	sending bool

	errOnce, fullOnce sync.Once
}

// storeMsg asks for file to be kept as name, or with none, for what is
// kept as name to be dropped.
type storeMsg struct {
	name string
	file *os.File
}

// devStore is the store in use, set at the start, before anything that
// uses it runs.
var devStore *deviceStore

// newDeviceStore returns the store behind $NOTIFY_SOCKET, nil for none.
func newDeviceStore(notifySocket string) *deviceStore {
	// x/sys takes a leading '@' for the abstract namespace itself.
	if notifySocket == "" || notifySocket[0] != '/' && notifySocket[0] != '@' {
		return nil
	}
	sock, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		logindLogf("the descriptor store: %v; held devices will not be known after a restart", err)
		return nil
	}
	return &deviceStore{addr: &unix.SockaddrUnix{Name: notifySocket}, sock: sock, stored: map[string]bool{}}
}

// put has a copy of f kept as name, in place of what is kept as that now.
func (s *deviceStore) put(name string, f *os.File) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLocked(name)
	if len(s.stored) >= maxStoredDevices {
		s.fullOnce.Do(func() {
			logindLogf("more than %d devices held: the rest will not be known after a restart", maxStoredDevices)
		})
		return
	}
	s.stored[name] = true
	s.sendLocked(storeMsg{name, f})
}

// remove has what is kept as name dropped.
func (s *deviceStore) remove(name string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeLocked(name)
}

func (s *deviceStore) removeLocked(name string) {
	if !s.stored[name] {
		return
	}
	delete(s.stored, name)
	// What waits about it is out of date, so the queue does not grow with
	// time under a manager that does not read: one removal and one
	// descriptor for a name at most.
	s.queue = slices.DeleteFunc(s.queue, func(q storeMsg) bool {
		if q.name == name && q.file != nil {
			_ = q.file.Close()
		}
		return q.name == name
	})
	s.sendLocked(storeMsg{name, nil})
}

func (s *deviceStore) sendLocked(msg storeMsg) {
	if !s.sending {
		err := s.send(msg, unix.MSG_DONTWAIT)
		if !errors.Is(err, unix.EAGAIN) {
			s.failed(err)
			return
		}
	}
	if msg.file != nil {
		dup, err := dupFile(msg.file) // the caller's may close first
		if err != nil {
			s.failed(err)
			return
		}
		msg.file = dup
	}
	s.queue = append(s.queue, msg)
	if !s.sending {
		s.sending = true
		go s.drain()
	}
}

// drain sends the queue, waiting for room.
func (s *deviceStore) drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.queue) > 0 {
		msg := s.queue[0]
		s.queue = slices.Delete(s.queue, 0, 1)
		s.mu.Unlock()
		err := s.send(msg, 0)
		if msg.file != nil {
			_ = msg.file.Close()
		}
		s.mu.Lock()
		s.failed(err)
	}
	s.sending = false
}

func (s *deviceStore) send(msg storeMsg, flags int) error {
	body, oob := "FDSTOREREMOVE=1\nFDNAME="+msg.name, []byte(nil)
	if msg.file != nil {
		body, oob = "FDSTORE=1\nFDNAME="+msg.name, unix.UnixRights(int(msg.file.Fd()))
	}
	for {
		err := unix.Sendmsg(s.sock, []byte(body), oob, s.addr, flags|unix.MSG_NOSIGNAL)
		if err != unix.EINTR {
			return err
		}
	}
}

func (s *deviceStore) failed(err error) {
	if err != nil {
		s.errOnce.Do(func() {
			logindLogf("the descriptor store: %v; held devices may not be known after a restart (further failures are not logged)", err)
		})
	}
}

// saveDeviceLocked keeps the session's device key in the store, and
// forgetDeviceLocked drops it. Called with devicesMu held.
func (sd *sessionDevices) saveDeviceLocked(id string, key devKey) {
	devStore.put(deviceFDName(id, sd.controller, key, sd.ids[key]), sd.files[key])
}

func (sd *sessionDevices) forgetDeviceLocked(id string, key devKey) {
	devStore.remove(deviceFDName(id, sd.controller, key, sd.ids[key]))
}

// returnedDevices are those the service manager passed on that are not
// given back yet. Guarded by devicesMu.
var returnedDevices []storedDevice

// passedFDs are the descriptors the service manager passed on, with
// their names (sd_listen_fds_with_names), none unless $LISTEN_PID says
// that they are this process's. The variables go, for the commands the
// daemon runs.
func passedFDs() (fds []int, names []string) {
	pid, n, all := os.Getenv("LISTEN_PID"), os.Getenv("LISTEN_FDS"), os.Getenv("LISTEN_FDNAMES")
	for _, v := range []string{"LISTEN_PID", "LISTEN_PIDFDID", "LISTEN_FDS", "LISTEN_FDNAMES"} {
		_ = os.Unsetenv(v)
	}
	count, err := strconv.Atoi(n)
	if err != nil || count <= 0 || count > 65536 || pid != strconv.Itoa(os.Getpid()) {
		return nil, nil
	}
	split := strings.Split(all, ":")
	for i := range count {
		const first = 3 // SD_LISTEN_FDS_START
		if _, err := unix.FcntlInt(uintptr(first+i), unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
			continue
		}
		name := ""
		if len(split) == count {
			name = split[i]
		}
		fds, names = append(fds, first+i), append(names, name)
	}
	return fds, names
}

// receiveDevices takes what the daemon before left in the store. Each
// device goes back there at once, as slinit empties the store when it
// passes it on: should this daemon not live to give it back, the next
// one will.
func receiveDevices(fds []int, names []string) {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	for i, fd := range fds {
		d, ok := parseDeviceFDName(names[i])
		var st unix.Stat_t
		isDev := unix.Fstat(fd, &st) == nil && st.Mode&unix.S_IFMT == unix.S_IFCHR
		actual := devKey{unix.Major(uint64(st.Rdev)), unix.Minor(uint64(st.Rdev))}
		if !isDev {
			_ = unix.Close(fd) // a socket, say; not ours to do more with
			devStore.drop(names[i])
			continue
		}
		d.file = os.NewFile(uintptr(fd), devicePathFor(actual))
		if !ok || d.key != actual || slices.ContainsFunc(returnedDevices, func(o storedDevice) bool { return o.name == d.name }) {
			logindLogf("a stored descriptor %q is not the device its name says, closing it", names[i])
			dropAndClose(d.file)
			devStore.drop(names[i])
			continue
		}
		devStore.put(d.name, d.file)
		returnedDevices = append(returnedDevices, d)
	}
	// What is given back is told its controller by the bus name, so not
	// before the daemon has that.
	holdDevNotes(len(returnedDevices) > 0)
}

// drop removes a name this daemon did not store. slinit has let go of it
// already, systemd keeps it.
func (s *deviceStore) drop(name string) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stored[name] {
		s.sendLocked(storeMsg{name, nil})
	}
}

// devicePathFor is the node of a stored device, by which pauseDevice
// knows what stops it. For one unplugged since, which sysfs does not know
// any more, the major says it: only hidraw's is not fixed.
func devicePathFor(key devKey) string {
	if path, err := devPathForMajorMinor(key.major, key.minor); err == nil {
		return path
	}
	switch key.major {
	case 13:
		return "/dev/input/event"
	case 226:
		return "/dev/dri/card"
	}
	return "/dev/hidraw"
}

// takeReturnedLocked takes the returned devices that match out of the
// list. Called with devicesMu held.
func takeReturnedLocked(match func(storedDevice) bool) (out []storedDevice) {
	returnedDevices = slices.DeleteFunc(returnedDevices, func(d storedDevice) bool {
		if match(d) {
			out = append(out, d)
			return true
		}
		return false
	})
	return out
}

// refuseReturnedLocked stops and closes the returned devices that match.
func refuseReturnedLocked(match func(storedDevice) bool) {
	for _, d := range takeReturnedLocked(match) {
		dropAndClose(d.file)
		devStore.remove(d.name)
	}
}

// hasReturned reports whether a device of the session waits for its
// controller.
func hasReturned(id string) bool {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	return slices.ContainsFunc(returnedDevices, func(d storedDevice) bool { return d.session == id })
}

// giveBackDevices gives the session's controller, in control again, the
// devices it held. They are then as if the daemon had never been away: a
// VT switch it did not see is made up for, the controller told, and one
// unplugged meanwhile is "gone". Called with sessionMu held, so the
// session is there.
func giveBackDevices(id, controller string) {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	sd := devices[id]
	if sd == nil || !sd.controlled || sd.controller != controller {
		return
	}
	for _, d := range takeReturnedLocked(func(d storedDevice) bool { return d.session == id && d.controller == controller }) {
		if _, taken := sd.files[d.key]; taken {
			// Taken anew before this: the new one counts, and has the
			// name in the store if it is the same device's.
			dropAndClose(d.file)
			if d.name != deviceFDName(id, controller, d.key, sd.ids[d.key]) {
				devStore.remove(d.name)
			}
			continue
		}
		sd.files[d.key] = d.file
		if d.ident != 0 {
			if sd.ids == nil {
				sd.ids = map[devKey]uint64{}
			}
			sd.ids[d.key] = d.ident
		}
		if sd.deviceGone(d.key) {
			dropDeviceLocked(id, sd, d.key)
			continue
		}
		if deviceSuspended(d.file) {
			if sd.paused == nil {
				sd.paused = map[devKey]bool{}
			}
			sd.paused[d.key] = true
		}
	}
	if vtIsFront(id, sd.vtnr) {
		queueDevNotesLocked(resumeDevicesLocked(id, sd))
	} else {
		queueDevNotesLocked(pauseDevicesLocked(id, sd))
	}
}

// refuseOrphanDevices stops the returned devices of sessions that ended
// while no daemon ran, or whose controller is another by now.
func refuseOrphanDevices() {
	sessionMu.Lock()
	defer sessionMu.Unlock()
	controller := map[string]string{}
	for _, rec := range loadSessionRecords() {
		controller[rec.ID] = rec.Controller
	}
	devicesMu.Lock()
	defer devicesMu.Unlock()
	refuseReturnedLocked(func(d storedDevice) bool { return controller[d.session] != d.controller })
}

// settleReturned ends the giving back: what nobody was given is stopped.
// Unless this daemon is ending, or has lost the bus and will: nobody
// could be asked then, and the devices stay in the store for the next.
func (m *manager) settleReturned() {
	lost := m.conn != nil && m.conn.Context().Err() != nil
	devicesMu.Lock()
	defer devicesMu.Unlock()
	if lost || m.ending.begun() {
		for _, d := range takeReturnedLocked(func(storedDevice) bool { return true }) {
			_ = d.file.Close()
		}
		return
	}
	refuseReturnedLocked(func(storedDevice) bool { return true })
}

// Requests that ask a device whether it still answers its holder:
// EVIOCGVERSION, HIDIOCGRDESCSIZE, and DRM_IOCTL_AUTH_MAGIC, with the
// magic 0, which is nobody's, as libdrm's drmIsMaster.
const (
	eviocGVersion     = 0x80044501
	hidiocGRDescSize  = 0x80044801
	drmIoctlAuthMagic = 0x40046411
)

// deviceSuspended reports whether a descriptor is one that was paused:
// revoked, or without DRM master. A variable for the tests.
var deviceSuspended = func(f *os.File) bool {
	switch path := f.Name(); {
	case isDRMNode(path):
		return unix.IoctlSetPointerInt(int(f.Fd()), drmIoctlAuthMagic, 0) == unix.EACCES
	case isEvdevNode(path):
		_, err := unix.IoctlGetInt(int(f.Fd()), eviocGVersion)
		return err == unix.ENODEV
	case isHidrawNode(path):
		_, err := unix.IoctlGetInt(int(f.Fd()), hidiocGRDescSize)
		return err == unix.ENODEV
	}
	return false
}
