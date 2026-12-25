// Devices that come and go — logind's udev monitors, cut down to what
// this daemon has a use for.
//
// A compositor holds its keyboard, card or security key through
// TakeDevice. When one is unplugged systemd-logind tells the controller
// PauseDevice(major, minor, "gone") and forgets the device. Nothing did
// here: the daemon kept the dead descriptor, and since the kernel hands
// out the same minor again, the keyboard plugged back in was refused
// DeviceIsTaken to a compositor that had not released the old one first,
// and a device reopened by its name on a VT switch could be another than
// the one the session was given.
//
// So a small listener follows the kernel's uevents (NETLINK_KOBJECT_UEVENT),
// both groups: the kernel's own, which needs no udevd, for removals, and
// udevd's, sent when its rules have run, for a graphics card that makes a
// seat graphical (seatcaps.go). Both have the button watcher look at an
// input device that was added (button_linux.go).
//
// An event is only a hint. What it says is used to tell whether to look,
// never to decide: a device is gone when sysfs says so (deviceGone). So a
// lost event costs a look too many (ENOBUFS, when the socket's buffer ran
// over in a storm, looks at everything), and a forged one nothing, though
// the sender is checked as well. Without netlink, in a container, the
// listener ends and a device's absence is found when the session next
// touches it.
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// deviceIdentity names the device now behind major:minor: the inode
// number of its sysfs directory, which kernfs does not give to another
// as long as the system runs, while the minor is given out again at
// once. It is 0 when sysfs cannot say, and absent is true only when
// sysfs is there and the device is not.
func deviceIdentity(key devKey) (id uint64, absent bool) {
	var st unix.Stat_t
	err := unix.Stat(fmt.Sprintf("%s/dev/char/%d:%d", sysRoot, key.major, key.minor), &st)
	if err == nil {
		return st.Ino, false
	}
	return 0, errors.Is(err, unix.ENOENT) && unix.Stat(sysRoot+"/dev/char", &st) == nil
}

// deviceGone reports whether the device the session took as key has been
// removed, another one in its place or not. One whose identity was not
// learnt when it was taken is never said to be.
func (sd *sessionDevices) deviceGone(key devKey) bool {
	took := sd.ids[key]
	if took == 0 {
		return false
	}
	id, absent := deviceIdentity(key)
	return absent || (id != 0 && id != took)
}

// dropGoneDevices lets go of every device that has been removed, and
// tells its controller.
func (m *manager) dropGoneDevices() {
	devicesMu.Lock()
	for id, sd := range devices {
		for key := range sd.files {
			if sd.deviceGone(key) {
				m.dbgf("session %s: device %d:%d was removed", id, key.major, key.minor)
				dropDeviceLocked(id, sd, key)
			}
		}
	}
	devicesMu.Unlock()
	m.sendDevNotes()
}

// The multicast groups of NETLINK_KOBJECT_UEVENT.
const (
	ueventGroupKernel = 1
	ueventGroupUdev   = 2
)

// ueventRetry is how long the listener waits before it opens its socket
// again after a failure nobody expects. ueventBatch is how many messages
// are read before what they say is acted on.
// Variables for the tests, recvmsg too.
var (
	ueventRetry = 10 * time.Second
	ueventBatch = 256

	recvmsg = unix.Recvmsg
)

// openUeventSocket is a variable for the tests.
var openUeventSocket = func() (*os.File, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, unix.NETLINK_KOBJECT_UEVENT)
	if err != nil {
		return nil, err
	}
	err = unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PASSCRED, 1)
	if err == nil {
		err = unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK, Groups: ueventGroupKernel | ueventGroupUdev})
	}
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	return os.NewFile(uintptr(fd), "uevent"), nil
}

// watchUevents runs for the life of the daemon, or until it is clear that
// there is no netlink to listen to. It holds no lock while it waits.
func (m *manager) watchUevents() {
	logged := false
	for {
		f, err := openUeventSocket()
		switch {
		case err == nil:
			m.dropGoneDevices() // what went while nobody listened
			m.lookForButtons()  // and what came
			masterDeviceSeen.wake()
			m.ueventsLive.Store(true)
			err = m.readUevents(f)
			m.ueventsLive.Store(false)
			_ = f.Close()
			// Both look by themselves from now on.
			m.lookForButtons()
			masterDeviceSeen.wake()
		case errors.Is(err, unix.EPERM), errors.Is(err, unix.EACCES),
			errors.Is(err, unix.EAFNOSUPPORT), errors.Is(err, unix.EPROTONOSUPPORT):
			m.dbgf("no uevents (%v): an unplugged device is noticed when it is next used", err)
			return
		}
		if !logged {
			logged = true
			logindLogf("listening for uevents: %v; trying again every %v", err, ueventRetry)
		}
		time.Sleep(ueventRetry)
	}
}

// lookForButtons tells the button watcher that an input device appeared.
func (m *manager) lookForButtons() {
	if w := m.lidWatcher.Load(); w != nil {
		w.lookForDevices()
	}
}

// lookFor has what appeared looked for.
func (m *manager) lookFor(h ueventHints) {
	if h.graphics {
		masterDeviceSeen.wake()
	}
	if h.input {
		m.lookForButtons()
	}
}

// ueventLate is when what a uevent told of is looked for again: without
// devtmpfs and udevd the node is made by somebody who may be later than the
// look the uevent itself gives reason for. A variable for the tests.
var ueventLate = 10 * time.Second

// lateLook is that second look: at least ueventLate after each uevent, and
// one in that time however many there are.
type lateLook struct {
	mu        sync.Mutex
	armed     bool
	due, next ueventHints // for this look, and since it was arranged
}

func (l *lateLook) after(h ueventHints, look func(ueventHints)) {
	if !h.graphics && !h.input {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.armed {
		l.next.graphics = l.next.graphics || h.graphics
		l.next.input = l.next.input || h.input
		return
	}
	l.armed, l.due = true, h
	time.AfterFunc(ueventLate, func() {
		l.mu.Lock()
		due, next := l.due, l.next
		l.armed, l.next = false, ueventHints{}
		l.mu.Unlock()
		look(due)
		l.after(next, look)
	})
}

// ueventHints is what a batch of messages gives reason to look at.
type ueventHints struct {
	removed  bool // a device a session may hold
	graphics bool // a card or framebuffer, or anything that makes a seat graphical
	input    bool // an input device that may have a key or switch to watch
}

// readUevents acts on what f receives until it fails.
func (m *manager) readUevents(f *os.File) error {
	rc, err := f.SyscallConn()
	if err != nil {
		return err
	}
	buf := make([]byte, 16<<10)
	oob := make([]byte, unix.CmsgSpace(unix.SizeofUcred))
	for {
		var h ueventHints
		var rerr error
		err := rc.Read(func(fd uintptr) bool {
			h, rerr = recvUevents(int(fd), buf, oob)
			return rerr != unix.EAGAIN
		})
		if err != nil {
			return err
		}
		if h.removed {
			m.dropGoneDevices()
		}
		m.lookFor(h)
		m.late.after(h, m.lookFor)
		if rerr != nil {
			return rerr
		}
	}
}

// recvUevents reads what is queued on fd, up to ueventBatch messages,
// into one set of hints. EAGAIN says there was nothing.
func recvUevents(fd int, buf, oob []byte) (h ueventHints, err error) {
	for i := range ueventBatch {
		n, oobn, flags, from, err := recvmsg(fd, buf, oob, unix.MSG_DONTWAIT)
		switch {
		case err == unix.EINTR:
			continue
		case err == unix.EAGAIN && i > 0:
			return h, nil
		case err == unix.ENOBUFS, err == nil && flags&unix.MSG_TRUNC != 0:
			// Messages were lost, or the end of one: look at everything.
			h = ueventHints{removed: true, graphics: true, input: true}
			continue
		case err != nil:
			return h, err
		}
		if !ueventFrom(from, oob[:oobn]) {
			continue
		}
		g := parseUevent(buf[:n])
		h.removed = h.removed || g.removed
		h.graphics = h.graphics || g.graphics
		h.input = h.input || g.input
	}
	return h, nil
}

// ueventFrom accepts what the kernel multicasts to its group and what a
// process of root does to udevd's, as sd_device_monitor_receive. A
// variable for the tests.
var ueventFrom = func(from unix.Sockaddr, oob []byte) bool {
	nl, ok := from.(*unix.SockaddrNetlink)
	if !ok {
		return false
	}
	msgs, err := unix.ParseSocketControlMessage(oob)
	if err != nil || len(msgs) == 0 {
		return false
	}
	cred, err := unix.ParseUnixCredentials(&msgs[0])
	if err != nil || cred.Uid != 0 {
		return false
	}
	switch nl.Groups {
	case ueventGroupKernel:
		return nl.Pid == 0
	case ueventGroupUdev:
		return true
	}
	return false // unicast
}

// parseUevent reads one message: NUL-separated KEY=value pairs, behind
// "action@devpath" from the kernel and behind a binary header from udevd
// ("libudev"), whose fields 4 and 5 say where the pairs begin and how
// long they are, in the machine's byte order.
func parseUevent(b []byte) (h ueventHints) {
	if bytes.HasPrefix(b, []byte("libudev\x00")) {
		const header = 8 + 4*4
		if len(b) < header {
			return h
		}
		off, size := binary.NativeEndian.Uint32(b[16:]), binary.NativeEndian.Uint32(b[20:])
		if uint64(off) < header || uint64(off)+uint64(size) > uint64(len(b)) {
			return h
		}
		b = b[off : off+size]
	}
	var action, subsystem, tags []byte
	node := false
	for _, kv := range bytes.Split(b, []byte{0}) {
		k, v, _ := bytes.Cut(kv, []byte{'='})
		switch string(k) {
		case "ACTION":
			action = v
		case "SUBSYSTEM":
			subsystem = v
		case "TAGS":
			tags = v
		case "MAJOR":
			node = true
		}
	}
	card := false
	switch string(subsystem) {
	case "drm":
		card = true
		h.removed = node
	case "input", "hidraw":
		h.removed = node
	case "graphics":
		card = true
	}
	if string(action) == "remove" {
		return ueventHints{removed: h.removed}
	}
	return ueventHints{
		graphics: card || bytes.Contains(tags, []byte(":master-of-seat:")),
		input:    node && string(action) == "add" && string(subsystem) == "input",
	}
}

// wakeup lets any number of goroutines wait for the next wake.
type wakeup struct {
	mu sync.Mutex
	ch chan struct{}
}

// next is closed by the next wake.
func (w *wakeup) next() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ch == nil {
		w.ch = make(chan struct{})
	}
	return w.ch
}

func (w *wakeup) wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.ch != nil {
		close(w.ch)
		w.ch = nil
	}
}
