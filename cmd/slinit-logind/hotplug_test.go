package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// unplug removes a fakeSysDev device.
func unplug(t *testing.T, major, minor uint32, subsystem, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(sysRoot, "dev", "char", fmt.Sprintf("%d:%d", major, minor))); err != nil {
		t.Fatal(err)
	}
	// Renamed, not removed: its inode number must not be given out
	// again, as kernfs does not.
	dir := filepath.Join(sysRoot, "devices", "virtual", subsystem, name)
	if err := os.Rename(dir, dir+".gone"); err != nil {
		t.Fatal(err)
	}
}

// hidraw takes the fake hidraw0, /dev/null behind it, for session c1.
func hidraw(t *testing.T) {
	t.Helper()
	fakeSysDev(t, 1, 3, "hidraw", "hidraw0", "null")
	resetDevices()
	t.Cleanup(resetDevices)
	captureRevokes(t)
	controls(t, "c1", ":1.10")
	fd, _, err := takeDevice("c1", ":1.10", 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(int(fd))
}

func holds(id string, key devKey) bool {
	devicesMu.Lock()
	defer devicesMu.Unlock()
	return devices[id] != nil && devices[id].files[key] != nil
}

func kernelMsg(action, subsystem string, more ...string) []byte {
	kv := append([]string{action + "@/devices/x", "ACTION=" + action, "DEVPATH=/devices/x", "SUBSYSTEM=" + subsystem}, more...)
	return []byte(strings.Join(kv, "\x00") + "\x00")
}

func udevMsg(props ...string) []byte {
	body := strings.Join(props, "\x00") + "\x00"
	b := make([]byte, 40, 40+len(body))
	copy(b, "libudev\x00")
	binary.BigEndian.PutUint32(b[8:], 0xfeedcafe)
	binary.NativeEndian.PutUint32(b[12:], 40)
	binary.NativeEndian.PutUint32(b[16:], 40)
	binary.NativeEndian.PutUint32(b[20:], uint32(len(body)))
	return append(b, body...)
}

// ueventPipe runs the listener on a socket of the test's own.
func ueventPipe(t *testing.T, m *manager) (send func([]byte)) {
	t.Helper()
	p, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	prev := ueventFrom
	ueventFrom = func(unix.Sockaddr, []byte) bool { return true }
	f := os.NewFile(uintptr(p[0]), "uevent")
	done := make(chan struct{})
	go func() { defer close(done); _ = m.readUevents(f) }()
	t.Cleanup(func() {
		f.Close()
		<-done
		ueventFrom = prev
		unix.Close(p[1])
	})
	return func(b []byte) {
		if err := unix.Send(p[1], b, 0); err != nil {
			t.Fatal(err)
		}
	}
}

// A device that is unplugged leaves the session that holds it, and the
// controller is told "gone", as systemd does (session_device_free).
func TestUnpluggedDeviceIsGone(t *testing.T) {
	for name, msg := range map[string][]byte{
		"kernel":   kernelMsg("remove", "hidraw", "MAJOR=1", "MINOR=3"),
		"too long": append(kernelMsg("change", "net"), make([]byte, 32<<10)...), // as good as lost
	} {
		t.Run(name, func(t *testing.T) {
			hidraw(t)
			notes := make(chan devNote, 8)
			prev := sendDevNoteFunc
			sendDevNoteFunc = func(_ *manager, n devNote) error { notes <- n; return nil }
			t.Cleanup(func() { sendDevNoteFunc = prev })
			m := &manager{}
			send := ueventPipe(t, m)

			// An event while the device is there changes nothing,
			// whatever it says.
			m.dropGoneDevices()
			if !holds("c1", devKey{1, 3}) {
				t.Fatal("a device that is there was let go of")
			}
			unplug(t, 1, 3, "hidraw", "hidraw0")
			send(msg)
			select {
			case n := <-notes:
				if n.member != "PauseDevice" || n.how != "gone" || n.key != (devKey{1, 3}) || n.controller != ":1.10" {
					t.Errorf("note %+v, want PauseDevice 1:3 gone for :1.10", n)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the controller was not told")
			}
			if holds("c1", devKey{1, 3}) {
				t.Error("the unplugged device is still held")
			}
		})
	}
}

// Plugged back in, the device has the same minor. Taking it again was
// refused DeviceIsTaken for as long as the old one was held. The "gone"
// for the old one must not follow: it would be taken for the new one's.
func TestTakeDeviceAfterReplug(t *testing.T) {
	hidraw(t)
	notes := captureNotes(t)
	unplug(t, 1, 3, "hidraw", "hidraw0")
	fakeSysDev(t, 1, 3, "hidraw", "hidraw0", "null")
	fd, _, err := takeDevice("c1", ":1.10", 1, 3)
	if err != nil {
		t.Fatalf("TakeDevice of the device plugged back in: %v", err)
	}
	unix.Close(int(fd))
	m := &manager{}
	m.dropGoneDevices()
	if !holds("c1", devKey{1, 3}) {
		t.Error("the new device was let go of as if it were the old one")
	}
	if len(*notes) != 0 {
		t.Errorf("notes %+v, want none", *notes)
	}
	// And the same one twice is still refused.
	if _, _, err := takeDevice("c1", ":1.10", 1, 3); err == nil || err.Name != "org.freedesktop.login1.DeviceIsTaken" {
		t.Errorf("second TakeDevice: %v, want DeviceIsTaken", err)
	}
}

// A paused input node is reopened by its name on resume. With another
// device behind the name by then, the session gets "gone", not a
// descriptor of a device it never asked for.
func TestResumeOfAReplacedDevice(t *testing.T) {
	hidraw(t)
	notes := captureNotes(t)
	devicesMu.Lock()
	pauseDevicesLocked("c1", devices["c1"])
	devicesMu.Unlock()
	unplug(t, 1, 3, "hidraw", "hidraw0")
	fakeSysDev(t, 1, 3, "hidraw", "hidraw0", "null")
	(&manager{}).syncDevicesToVT()
	if len(*notes) != 1 || (*notes)[0].how != "gone" {
		t.Errorf("notes %+v, want one PauseDevice gone", *notes)
	}
	if holds("c1", devKey{1, 3}) {
		t.Error("the device is still held")
	}
}

// Without sysfs nothing says the device is gone, so it is not.
func TestNoSysfsIsNotGone(t *testing.T) {
	hidraw(t)
	root := sysRoot
	sysRoot = filepath.Join(root, "unmounted")
	(&manager{}).dropGoneDevices()
	sysRoot = root
	if !holds("c1", devKey{1, 3}) {
		t.Error("every device was let go of because sysfs was not there")
	}
}

// The reply to ReleaseDevice comes after the "gone" it causes, or a
// compositor taking the device again would lose the second hold to it.
func TestReleaseDeviceRepliesAfterGone(t *testing.T) {
	hidraw(t)
	release, reached := make(chan struct{}), make(chan struct{})
	prev := sendDevNoteFunc
	sendDevNoteFunc = func(*manager, devNote) error { close(reached); <-release; return nil }
	t.Cleanup(func() { sendDevNoteFunc = prev })
	done := make(chan *dbus.Error, 1)
	go func() { done <- (&sessionObject{m: &manager{}, id: "c1"}).ReleaseDevice(":1.10", 1, 3) }()
	<-reached
	select {
	case <-done:
		t.Error("ReleaseDevice returned before its signal was sent")
		close(release)
		return
	case <-time.After(50 * time.Millisecond): // only a wrong one can be seen here
	}
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestParseUevent(t *testing.T) {
	cut := udevMsg("ACTION=add", "SUBSYSTEM=drm", "MAJOR=226")
	badOff := append([]byte(nil), cut...)
	binary.NativeEndian.PutUint32(badOff[16:], 0xffffffff)
	badLen := append([]byte(nil), cut...)
	binary.NativeEndian.PutUint32(badLen[20:], 0xffffffff)
	inHeader := append([]byte(nil), cut...)
	binary.NativeEndian.PutUint32(inHeader[16:], 4)
	binary.NativeEndian.PutUint32(inHeader[20:], uint32(len(inHeader)-4))
	for _, c := range []struct {
		name string
		msg  []byte
		want ueventHints
	}{
		{"keyboard unplugged", kernelMsg("remove", "input", "MAJOR=13", "MINOR=64", "DEVNAME=input/event0"), ueventHints{removed: true}},
		{"input parent unplugged", kernelMsg("remove", "input"), ueventHints{}},
		{"card unplugged", kernelMsg("remove", "drm", "MAJOR=226"), ueventHints{removed: true}},
		{"security key unplugged, from udevd", udevMsg("ACTION=remove", "SUBSYSTEM=hidraw", "MAJOR=245"), ueventHints{removed: true}},
		{"disk unplugged", kernelMsg("remove", "block", "MAJOR=8"), ueventHints{}},
		{"keyboard plugged in", kernelMsg("add", "input", "MAJOR=13"), ueventHints{input: true}},
		{"input parent", kernelMsg("add", "input"), ueventHints{}},
		{"keyboard's LED changed", kernelMsg("change", "input", "MAJOR=13"), ueventHints{}},
		{"card", cut, ueventHints{graphics: true}},
		{"framebuffer", kernelMsg("add", "graphics", "MAJOR=29"), ueventHints{graphics: true}},
		{"tagged display controller", udevMsg("ACTION=add", "SUBSYSTEM=pci", "TAGS=:seat:master-of-seat:"), ueventHints{graphics: true}},
		{"tagged something like it", udevMsg("ACTION=add", "SUBSYSTEM=pci", "TAGS=:not-master-of-seat:"), ueventHints{}},
		{"empty", nil, ueventHints{}},
		{"header cut short", cut[:20], ueventHints{}},
		{"offset past the end", badOff, ueventHints{}},
		{"length past the end", badLen, ueventHints{}},
		{"offset inside the header", inHeader, ueventHints{}},
	} {
		if got := parseUevent(c.msg); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

// Only the kernel speaks on its group and only root on udevd's.
func TestUeventSender(t *testing.T) {
	cred := func(uid uint32) []byte { return unix.UnixCredentials(&unix.Ucred{Pid: 1, Uid: uid}) }
	for _, c := range []struct {
		name string
		from unix.Sockaddr
		oob  []byte
		want bool
	}{
		{"kernel", &unix.SockaddrNetlink{Groups: ueventGroupKernel}, cred(0), true},
		{"a process on the kernel's group", &unix.SockaddrNetlink{Groups: ueventGroupKernel, Pid: 42}, cred(0), false},
		{"udevd", &unix.SockaddrNetlink{Groups: ueventGroupUdev, Pid: 42}, cred(0), true},
		{"a user on udevd's group", &unix.SockaddrNetlink{Groups: ueventGroupUdev, Pid: 42}, cred(1000), false},
		{"unicast", &unix.SockaddrNetlink{Pid: 42}, cred(0), false},
		{"no credentials", &unix.SockaddrNetlink{Groups: ueventGroupKernel}, nil, false},
		{"not netlink", &unix.SockaddrUnix{}, cred(0), false},
	} {
		if got := ueventFrom(c.from, c.oob); got != c.want {
			t.Errorf("%s: accepted %v, want %v", c.name, got, c.want)
		}
	}
}

// The real socket opens for an ordinary user, or says why not with an
// error the listener ends on.
func TestUeventSocketOpens(t *testing.T) {
	f, err := openUeventSocket()
	if err != nil {
		t.Skipf("no uevent socket here: %v", err)
	}
	defer f.Close()
	buf, oob := make([]byte, 16<<10), make([]byte, unix.CmsgSpace(unix.SizeofUcred))
	if _, err := recvUevents(int(f.Fd()), buf, oob); err != nil && err != unix.EAGAIN {
		t.Errorf("reading it: %v", err)
	}
}

// Without netlink the listener ends, rather than trying for ever.
func TestNoNetlinkEndsTheListener(t *testing.T) {
	prev := openUeventSocket
	openUeventSocket = func() (*os.File, error) { return nil, unix.EPROTONOSUPPORT }
	t.Cleanup(func() { openUeventSocket = prev })
	done := make(chan struct{})
	go func() { (&manager{}).watchUevents(); close(done) }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("the listener goes on without netlink")
	}
}

// Swapped while its node was being opened, a device is neither handed out
// nor resumed: the descriptor is the other's.
func TestDeviceSwappedWhileOpened(t *testing.T) {
	swap := func(t *testing.T) {
		prev := openDevice
		openDevice = func(path string) (*os.File, error) {
			unplug(t, 1, 3, "hidraw", "hidraw0")
			fakeSysDev(t, 1, 3, "hidraw", "hidraw0", "null")
			return prev("/dev/null")
		}
		t.Cleanup(func() { openDevice = prev })
	}
	t.Run("take", func(t *testing.T) {
		fakeSysDev(t, 1, 3, "hidraw", "hidraw0", "null")
		resetDevices()
		t.Cleanup(resetDevices)
		controls(t, "c1", ":1.10")
		swap(t)
		if fd, _, err := takeDevice("c1", ":1.10", 1, 3); err == nil {
			unix.Close(int(fd))
			t.Error("handed out")
		}
		if holds("c1", devKey{1, 3}) {
			t.Error("held")
		}
	})
	t.Run("resume", func(t *testing.T) {
		hidraw(t)
		notes := captureNotes(t)
		devicesMu.Lock()
		// By a name that has it reopened.
		f := openNull(t)
		fd, err := unix.Dup(int(f.Fd()))
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		devices["c1"].files[devKey{1, 3}].Close()
		devices["c1"].files[devKey{1, 3}] = os.NewFile(uintptr(fd), "/dev/hidraw0")
		pauseDevicesLocked("c1", devices["c1"])
		devicesMu.Unlock()
		swap(t)
		(&manager{}).syncDevicesToVT()
		if len(*notes) != 1 || (*notes)[0].how != "gone" || holds("c1", devKey{1, 3}) {
			t.Errorf("notes %+v, want the device gone", *notes)
		}
	})
}

// A "gone" that still waits when the device is taken again is about the
// hold before, and is not sent.
func TestTakeDeviceForgetsAnEarlierGone(t *testing.T) {
	hidraw(t)
	if err := releaseDevice("c1", ":1.10", 1, 3); err != nil { // queued, not sent
		t.Fatal(err)
	}
	fd, _, err := takeDevice("c1", ":1.10", 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(int(fd))
	devicesMu.Lock()
	defer devicesMu.Unlock()
	devNotesMu.Lock()
	defer devNotesMu.Unlock()
	if len(devNotes) != 0 {
		t.Errorf("still to be sent: %+v", devNotes)
	}
}

// takesHidraw is session c1 on seat0, its controller holding hidraw0 and
// having let go of it: the "gone" is queued.
func takesHidraw(t *testing.T) *sessionObject {
	t.Helper()
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0", Class: "user"})
	isControllerFn = isController
	hidraw(t)
	if err := releaseDevice("c1", ":1.10", 1, 3); err != nil {
		t.Fatal(err)
	}
	return &sessionObject{m: m, id: "c1"}
}

// A "gone" already on its way goes before the reply to TakeDevice, or it
// would be taken for the new hold's.
func TestTakeDeviceRepliesAfterGone(t *testing.T) {
	so := takesHidraw(t)
	release, reached := make(chan struct{}), make(chan struct{})
	prev := sendDevNoteFunc
	sendDevNoteFunc = func(*manager, devNote) error { close(reached); <-release; return nil }
	t.Cleanup(func() { sendDevNoteFunc = prev })
	so.m.sendDevNotes()
	<-reached
	done := make(chan *dbus.Error, 1)
	go func() {
		fd, _, err := so.TakeDevice(":1.10", 1, 3)
		if err == nil {
			unix.Close(int(fd))
		}
		done <- err
	}()
	select {
	case <-done:
		t.Error("TakeDevice replied before the signal of the earlier hold was sent")
		close(release)
		return
	case <-time.After(50 * time.Millisecond): // only a wrong one can be seen here
	}
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// The session switched away from between taking the device and the reply:
// PauseDevice has gone out by then, and the reply must not say "active".
func TestTakeDevicePausedBeforeTheReply(t *testing.T) {
	so := takesHidraw(t)
	// Something to send for another device, and the switch with it.
	prev, prevSpawn := sendDevNoteFunc, spawnDevNotes
	t.Cleanup(func() { sendDevNoteFunc, spawnDevNotes = prev, prevSpawn })
	spawnDevNotes = func(f func()) { f() }
	sendDevNoteFunc = func(_ *manager, n devNote) error {
		if n.key == (devKey{9, 9}) {
			devicesMu.Lock()
			pauseDevicesLocked("c1", devices["c1"])
			devicesMu.Unlock()
		}
		return nil
	}
	devicesMu.Lock()
	queueDevNotesLocked([]devNote{{session: "c1", controller: ":1.10", member: "PauseDevice", key: devKey{9, 9}}})
	devicesMu.Unlock()
	fd, inactive, err := so.TakeDevice(":1.10", 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(int(fd))
	if !inactive {
		t.Error("the reply says active for a device that was paused")
	}
}

// The kernel dropped events: anything may have happened.
func TestLostUeventsLookAtEverything(t *testing.T) {
	prev := recvmsg
	t.Cleanup(func() { recvmsg = prev })
	errs := []error{unix.ENOBUFS, unix.EAGAIN}
	recvmsg = func(int, []byte, []byte, int) (int, int, int, unix.Sockaddr, error) {
		err := errs[0]
		errs = errs[1:]
		return 0, 0, 0, nil, err
	}
	h, err := recvUevents(0, nil, nil)
	if err != nil || h != (ueventHints{removed: true, graphics: true, input: true}) {
		t.Errorf("hints %+v, error %v; want everything looked at", h, err)
	}
}

// What was unplugged before the socket was open is found without an event.
func TestListenerLooksOnceItListens(t *testing.T) {
	hidraw(t)
	unplug(t, 1, 3, "hidraw", "hidraw0")
	notes := captureNotes(t)
	p, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(p[1])
	prev, prevRetry, prevRecv := openUeventSocket, ueventRetry, recvmsg
	t.Cleanup(func() { openUeventSocket, ueventRetry, recvmsg = prev, prevRetry, prevRecv })
	ueventRetry = time.Millisecond
	opened := 0
	var seen <-chan struct{}
	graphicalLook := func(when string) {
		select {
		case <-seen:
		default:
			t.Errorf("%s: a seat that waits for a card is not probed", when)
		}
		seen = masterDeviceSeen.next()
	}
	seen = masterDeviceSeen.next()
	openUeventSocket = func() (*os.File, error) {
		if opened++; opened > 1 {
			graphicalLook("after a failure")
			return nil, unix.EPROTONOSUPPORT // ends the listener
		}
		return os.NewFile(uintptr(p[0]), "uevent"), nil
	}
	recvmsg = func(int, []byte, []byte, int) (int, int, int, unix.Sockaddr, error) {
		graphicalLook("once it listens")
		return 0, 0, 0, nil, unix.EBADF
	}
	(&manager{}).watchUevents()
	if opened != 2 {
		t.Errorf("the socket was opened %d times, want again after a failure", opened)
	}
	if len(*notes) != 1 || (*notes)[0].how != "gone" {
		t.Errorf("notes %+v, want the unplugged device gone", *notes)
	}
}
