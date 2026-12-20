package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// storeManager is the service manager's side: slinit's own notify socket
// and store, with the commands slinit-logind uses.
type storeManager struct {
	l     *process.NotifySocketListener
	store *process.FDStore
	mu    sync.Mutex
	names []string
}

func (s *storeManager) OnNotify(msg process.NotifyMessage, fds []*os.File) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if msg.FDStoreRemove {
		s.store.Remove(func(n string) bool { return n == msg.FDName })
		s.names = slices.DeleteFunc(s.names, func(n string) bool { return n == msg.FDName })
		return
	}
	for _, f := range fds {
		if s.store.Add(process.FDStoreEntry{Name: msg.FDName, File: f}) == nil {
			s.names = append(s.names, msg.FDName)
		}
	}
}

// kept is the names in the store once all that was sent has been read.
func (s *storeManager) kept(t *testing.T) []string {
	t.Helper()
	settleStore(t)
	if !s.l.Sync(20 * time.Second) {
		t.Fatal("the notify socket does not answer")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.names) != s.store.Len() {
		t.Fatalf("%d names for %d descriptors", len(s.names), s.store.Len())
	}
	return slices.Sorted(slices.Values(s.names))
}

// settleStore waits until the daemon's queue is sent.
func settleStore(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); devStore != nil; time.Sleep(time.Millisecond) {
		devStore.mu.Lock()
		busy := devStore.sending
		devStore.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the messages to the service manager are not sent")
		}
	}
}

func useStore(t *testing.T, socket string) {
	t.Helper()
	prev := devStore
	devStore = newDeviceStore(socket)
	t.Cleanup(func() { devStore = prev })
}

var (
	nullKey = devKey{1, 3} // /dev/null, which plays a keyboard
	zeroKey = devKey{1, 5} // /dev/zero, a card
	fullKey = devKey{1, 7} // /dev/full, a hidraw node
)

// storeWorld is session c1 of :1.ctl on VT 4, in front, with a service
// manager that keeps descriptors, and devices it can take: files of the
// kernel's own that stand in for them, as sysfs says here.
func storeWorld(t *testing.T) (*manager, *sessionObject, *storeManager) {
	t.Helper()
	dir, err := os.MkdirTemp("", "fds")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	process.SetNotifySocketRoot(dir)
	t.Cleanup(func() { process.SetNotifySocketRoot("/run/slinit/notify") })
	l, err := process.NewNotifySocketListener("l", uint32(os.Getuid()), uint32(os.Getgid()))
	if err != nil {
		t.Fatal(err)
	}
	s := &storeManager{l: l, store: process.NewFDStore(1000)}
	l.Start(s)
	t.Cleanup(func() { l.Stop(); s.store.Close() })

	origRoot := sysRoot
	sysRoot = t.TempDir()
	t.Cleanup(func() { sysRoot = origRoot })
	fakeDevice(t, nullKey, "input", "event3")
	fakeDevice(t, zeroKey, "drm", "card0")
	fakeDevice(t, fullKey, "hidraw", "hidraw0")
	origOpen := openDevice
	openDevice = func(path string) (*os.File, error) {
		real := map[string]string{"/dev/input/event3": "/dev/null", "/dev/hidraw0": "/dev/full"}[path]
		fd, err := unix.Open(real, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		return os.NewFile(uintptr(fd), path), err
	}
	t.Cleanup(func() { openDevice = origOpen })
	suspended(t)

	m := setterWorld(t, SessionRecord{ID: "c1", UserID: 1000, Type: "wayland", SeatID: "seat0", VTNr: 4})
	isControllerFn = isController
	resetDevices()
	useStore(t, l.Path())
	t.Cleanup(func() {
		resetDevices()
		settleStore(t)
		devicesMu.Lock()
		refuseReturnedLocked(func(storedDevice) bool { return true })
		devicesMu.Unlock()
		holdDevNotes(false)
	})
	owners(t, map[string]nameOwner{":1.ctl": {1000, 77}, ":1.alice": {1000, 78}})
	setVT(t, 4)
	so := &sessionObject{m: m, id: "c1"}
	if err := so.TakeControl(":1.ctl", false); err != nil {
		t.Fatal(err)
	}
	return m, so, s
}

func fakeDevice(t *testing.T, key devKey, subsystem, name string) {
	t.Helper()
	for _, d := range []string{"class/" + subsystem, "devices/" + name, "dev/char"} {
		if err := os.MkdirAll(filepath.Join(sysRoot, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	node := name
	if subsystem == "input" {
		node = "input/" + name
	} else if subsystem == "drm" {
		node = "dri/" + name
	}
	dev := filepath.Join(sysRoot, "devices", name)
	if err := os.WriteFile(filepath.Join(dev, "uevent"), []byte("DEVNAME="+node+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(filepath.Join(sysRoot, "class", subsystem), filepath.Join(dev, "subsystem"))
	link := filepath.Join(sysRoot, "dev/char", fmt.Sprintf("%d:%d", key.major, key.minor))
	_ = os.Remove(link)
	if err := os.Symlink(dev, link); err != nil {
		t.Fatal(err)
	}
}

// suspended says which nodes answer as paused ones do.
func suspended(t *testing.T, paths ...string) {
	t.Helper()
	prev := deviceSuspended
	deviceSuspended = func(f *os.File) bool { return slices.Contains(paths, f.Name()) }
	t.Cleanup(func() { deviceSuspended = prev })
}

func take(t *testing.T, controller string, keys ...devKey) {
	t.Helper()
	for _, k := range keys {
		fd, _, err := takeDevice("c1", controller, k.major, k.minor)
		if err != nil {
			t.Fatal(err)
		}
		unix.Close(int(fd))
	}
}

// die loses what a daemon that dies loses. Nothing is stopped.
func die(t *testing.T) {
	t.Helper()
	settleStore(t)
	devicesMu.Lock()
	defer devicesMu.Unlock()
	for id, sd := range devices {
		for _, f := range sd.files {
			f.Close()
		}
		delete(devices, id)
	}
	if devStore != nil {
		devStore = &deviceStore{addr: devStore.addr, sock: devStore.sock, stored: map[string]bool{}}
	}
}

// passOn is what the next daemon gets.
func (s *storeManager) passOn(t *testing.T) (fds []int, names []string) {
	t.Helper()
	s.kept(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names = nil
	for _, e := range s.store.Drain() {
		fd, err := unix.FcntlInt(e.File.Fd(), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		e.File.Close()
		fds, names = append(fds, fd), append(names, e.Name)
	}
	return fds, names
}

// restart is the start of the next daemon, as main goes.
func (s *storeManager) restart(t *testing.T, m *manager) {
	t.Helper()
	die(t)
	receiveDevices(s.passOn(t))
	refuseOrphanDevices()
	m.adoptControllers()
}

func named(m *manager) {
	holdDevNotes(false)
	m.sendDevNotes()
}

func members(notes []devNote) (out []string) {
	for _, n := range notes {
		out = append(out, n.member+" "+n.how)
	}
	return out
}

// The devices a compositor was handed are paused on the first VT switch
// after a restart of the daemon, and given back on the next: until now
// they were nobody's, and a session in the background read the keyboard.
func TestDevicesSurviveARestart(t *testing.T) {
	m, so, s := storeWorld(t)
	notes, revoked := captureNotes(t), captureRevokes(t)
	take(t, ":1.ctl", nullKey, fullKey)
	before := s.kept(t)
	if len(before) != 2 {
		t.Fatalf("in the store: %q, want the two devices", before)
	}

	s.restart(t, m)
	named(m)
	if len(revoked) != 0 || len(*notes) != 0 {
		t.Fatalf("a session in front: revoked %v, notes %v, want none", revoked, members(*notes))
	}
	if devicePaused("c1", nullKey) || holdsDevice("c1", ":1.ctl", nullKey) != nil {
		t.Fatal("the keyboard is not held, live, as before the restart")
	}
	if got := s.kept(t); !reflect.DeepEqual(got, before) {
		t.Errorf("in the store after the restart: %q, want %q", got, before)
	}
	// The compositor reads through the same open file: one put in
	// blocking mode on the way would hang it.
	devicesMu.Lock()
	fl, err := unix.FcntlInt(devices["c1"].files[nullKey].Fd(), unix.F_GETFL, 0)
	devicesMu.Unlock()
	if err != nil || fl&unix.O_NONBLOCK == 0 {
		t.Errorf("flags %#x after the restart, want O_NONBLOCK kept (%v)", fl, err)
	}

	setVT(t, 5)
	m.syncDevicesToVT()
	if len(revoked) != 2 || !reflect.DeepEqual(members(*notes), []string{"PauseDevice ", "PauseDevice "}) {
		t.Fatalf("after a switch away: revoked %v, notes %v", revoked, members(*notes))
	}
	*notes = nil
	setVT(t, 4)
	m.syncDevicesToVT()
	if !reflect.DeepEqual(members(*notes), []string{"ResumeDevice ", "ResumeDevice "}) {
		t.Fatalf("after the switch back: notes %v", members(*notes))
	}
	// The descriptor in the store is the new one: the old is revoked.
	if got := s.kept(t); !reflect.DeepEqual(got, before) {
		t.Errorf("in the store after a switch and back: %q, want %q", got, before)
	}
	devicesMu.Lock()
	f := devices["c1"].files[nullKey]
	if s.store.Add(process.FDStoreEntry{Name: "x", File: mustDup(t, f)}); s.store.Len() != 2 {
		t.Error("the store does not hold the keyboard's new descriptor")
	}
	devicesMu.Unlock()
	if err := so.ReleaseDevice(":1.ctl", 1, 3); err != nil {
		t.Error(err)
	}
}

func mustDup(t *testing.T, f *os.File) *os.File {
	t.Helper()
	g, err := dupFile(f)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// A switch that nobody saw is made up for: the session that is in the
// background by now loses its devices, and one that came back to the
// front gets them. Its controller hears of it only once the daemon has
// its bus name, or it would not take the signal for the daemon's.
func TestRestartMakesUpForASwitch(t *testing.T) {
	for name, tc := range map[string]struct {
		vt     uint32
		was    []string
		member string
		revoke int
		paused bool
	}{
		"away":                 {5, nil, "PauseDevice", 1, true},
		"away before the stop": {5, []string{"/dev/input/event3"}, "", 0, true},
		"back":                 {4, []string{"/dev/input/event3"}, "ResumeDevice", 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, s := storeWorld(t)
			notes, revoked := captureNotes(t), captureRevokes(t)
			take(t, ":1.ctl", nullKey)
			setVT(t, tc.vt)
			suspended(t, tc.was...)
			s.restart(t, m)
			m.sendDevNotes()
			if len(*notes) != 0 {
				t.Errorf("told before the daemon had its name: %v", members(*notes))
			}
			named(m)
			var got string
			if len(*notes) > 0 {
				got = (*notes)[0].member
			}
			if got != tc.member || len(*notes) > 1 || len(revoked) != tc.revoke || devicePaused("c1", nullKey) != tc.paused {
				t.Errorf("notes %v, revoked %v, paused %v; want %q, %d, %v", members(*notes), revoked, devicePaused("c1", nullKey), tc.member, tc.revoke, tc.paused)
			}
			if got := s.kept(t); len(got) != 1 {
				t.Errorf("in the store: %q, want the one device", got)
			}
		})
	}
}

// Nobody but the controller that held it gets a device back. It is
// revoked, and leaves the store.
func TestDevicesOfOthersAreRevoked(t *testing.T) {
	for name, change := range map[string]func(*testing.T, *manager){
		"the session ended": func(t *testing.T, m *manager) { os.Remove(sessionFile("c1")) },
		"the controller left": func(t *testing.T, m *manager) {
			owners(t, map[string]nameOwner{})
		},
		"another process has the name": func(t *testing.T, m *manager) {
			owners(t, map[string]nameOwner{":1.ctl": {1000, 99}})
		},
		"another controller since": func(t *testing.T, m *manager) {
			r := readRec(t, "c1")
			r.Controller, r.ControllerPIDFDID = ":1.alice", 78
			putSession(t, r)
		},
		"the bus daemon does not say": func(t *testing.T, m *manager) {
			prev := busNameOwner
			busNameOwner = func(*manager, string, time.Duration) (nameOwner, error) { return nameOwner{}, errors.New("timed out") }
			t.Cleanup(func() { busNameOwner = prev })
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, s := storeWorld(t)
			notes, revoked := captureNotes(t), captureRevokes(t)
			take(t, ":1.ctl", nullKey, fullKey)
			change(t, m)
			s.restart(t, m)
			named(m)
			if len(revoked) != 2 {
				t.Errorf("revoked %v, want both devices", revoked)
			}
			if holdsDevice("c1", ":1.ctl", nullKey) == nil || holdsDevice("c1", ":1.alice", nullKey) == nil {
				t.Error("the device was given back")
			}
			if got := s.kept(t); len(got) != 0 {
				t.Errorf("left in the store: %q", got)
			}
			if len(*notes) != 0 {
				t.Errorf("notes %v", members(*notes))
			}
		})
	}
}

// Those of a session that ended do not wait for the bus daemon, and nor
// do those of one that ends before its controller is back.
func TestEndedSessionsDevicesGoAtOnce(t *testing.T) {
	_, _, s := storeWorld(t)
	for name, end := range map[string]func(){
		"while no daemon ran": func() { os.Remove(sessionFile("c1")); refuseOrphanDevices() },
		"during the start":    func() { endControl("c1") },
	} {
		revoked := captureRevokes(t)
		if !hasController("c1") {
			_ = takeControl("c1", ":1.ctl", 4, false)
		}
		take(t, ":1.ctl", nullKey)
		die(t)
		receiveDevices(s.passOn(t))
		end()
		if len(revoked) != 1 || hasReturned("c1") || len(s.kept(t)) != 0 {
			t.Errorf("%s: revoked %v, still waiting %v, in the store %q", name, revoked, hasReturned("c1"), s.kept(t))
		}
	}
}

// A bus daemon slow to say who is who does not cost a compositor its
// keyboard: where devices wait for the answer it is asked once more.
func TestSlowBusDoesNotRevoke(t *testing.T) {
	m, _, s := storeWorld(t)
	revoked := captureRevokes(t)
	take(t, ":1.ctl", nullKey)
	busNameOwner = func(_ *manager, _ string, timeout time.Duration) (nameOwner, error) { // owners restores it
		if timeout < busNameTimeout {
			return nameOwner{}, errors.New("timed out")
		}
		return nameOwner{1000, 77}, nil
	}
	s.restart(t, m)
	if len(revoked) != 0 || holdsDevice("c1", ":1.ctl", nullKey) != nil {
		t.Errorf("revoked %v, held: %v", revoked, holdsDevice("c1", ":1.ctl", nullKey))
	}
}

// A daemon that is stopped, or dies, before it can give devices back
// leaves them, untouched, to the next.
func TestDevicesOutliveADaemonThatDidNotGiveThemBack(t *testing.T) {
	m, _, s := storeWorld(t)
	revoked := captureRevokes(t)
	take(t, ":1.ctl", nullKey)
	die(t)
	receiveDevices(s.passOn(t)) // and died
	if got := s.kept(t); len(got) != 1 {
		t.Fatalf("in the store of a daemon that has just started: %q", got)
	}
	devicesMu.Lock()
	for _, d := range takeReturnedLocked(func(storedDevice) bool { return true }) {
		d.file.Close()
	}
	devicesMu.Unlock()
	die(t)
	stopped := &manager{}
	stopped.ending.begin()
	receiveDevices(s.passOn(t))
	stopped.settleReturned()
	if got := s.kept(t); len(got) != 1 || len(revoked) != 0 || hasReturned("c1") {
		t.Fatalf("after a stop: in the store %q, revoked %v", got, revoked)
	}
	s.restart(t, m)
	if holdsDevice("c1", ":1.ctl", nullKey) != nil {
		t.Error("the third daemon did not give the device back")
	}
}

// The name is not believed: a descriptor of another device, or of none,
// is closed, and an input device revoked.
func TestStoredNameIsNotTrusted(t *testing.T) {
	m, _, s := storeWorld(t)
	revoked := captureRevokes(t)
	ident, _ := deviceIdentity(nullKey)
	good := deviceFDName("c1", ":1.ctl", nullKey, ident)
	open := func(path string) int {
		fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		return fd
	}
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer unix.Close(p[1])
	dup := open("/dev/null")
	// Told by a flag of its own: the number may be in use again by the time
	// it is looked at.
	if _, err := unix.FcntlInt(uintptr(dup), unix.F_SETFL, unix.O_APPEND); err != nil {
		t.Fatal(err)
	}
	die(t)
	receiveDevices([]int{p[0], open("/dev/full"), open("/dev/null"), dup, open("/dev/full")},
		[]string{good, good, good, good, "stored"})
	m.adoptControllers()
	if len(revoked) != 3 {
		t.Errorf("revoked %v, want the two of another device and the second of this one", revoked)
	}
	devicesMu.Lock()
	if sd := devices["c1"]; len(sd.files) != 1 || sd.files[nullKey] == nil {
		t.Errorf("given back: %v, want the one that is what it says", sd.files)
	} else {
		var st unix.Stat_t
		if err := unix.Fstat(int(sd.files[nullKey].Fd()), &st); err != nil || st.Rdev != unix.Mkdev(1, 3) {
			t.Errorf("given back as 1:3: a descriptor of %d:%d", unix.Major(st.Rdev), unix.Minor(st.Rdev))
		}
	}
	devicesMu.Unlock()
	if fl, err := unix.FcntlInt(uintptr(dup), unix.F_GETFL, 0); err == nil && fl&unix.O_APPEND != 0 {
		t.Error("the second descriptor of one name was not closed")
	}
	if got := s.kept(t); !reflect.DeepEqual(got, []string{good}) {
		t.Errorf("in the store: %q", got)
	}
}

// A device unplugged while no daemon ran, with another in its place by
// now, is not given back, and its controller is told it has gone.
func TestDeviceReplacedOverARestart(t *testing.T) {
	m, _, s := storeWorld(t)
	notes, revoked := captureNotes(t), captureRevokes(t)
	take(t, ":1.ctl", nullKey)
	fakeDevice(t, nullKey, "input", "event4")
	s.restart(t, m)
	named(m)
	if holdsDevice("c1", ":1.ctl", nullKey) == nil || len(revoked) != 1 || !reflect.DeepEqual(members(*notes), []string{"PauseDevice gone"}) {
		t.Errorf("revoked %v, notes %v", revoked, members(*notes))
	}
	if got := s.kept(t); len(got) != 0 {
		t.Errorf("left in the store: %q", got)
	}
}

// One the controller took anew before its devices were back is kept as
// it is; the old descriptor of it goes.
func TestDeviceTakenAnewBeforeItIsBack(t *testing.T) {
	_, _, s := storeWorld(t)
	revoked := captureRevokes(t)
	take(t, ":1.ctl", nullKey)
	die(t)
	receiveDevices(s.passOn(t))
	if err := takeControl("c1", ":1.ctl", 4, false); err != nil {
		t.Fatal(err)
	}
	take(t, ":1.ctl", nullKey)
	giveBackDevices("c1", ":1.ctl")
	if len(revoked) != 1 || hasReturned("c1") || len(s.kept(t)) != 1 {
		t.Errorf("revoked %v, in the store %q, want the old one and one", revoked, s.kept(t))
	}
}

// Another controller, there before the old one's devices are settled, is
// not given them.
func TestDevicesAreNotGivenToTheNextController(t *testing.T) {
	m, _, s := storeWorld(t)
	revoked := captureRevokes(t)
	take(t, ":1.ctl", nullKey)
	die(t)
	receiveDevices(s.passOn(t))
	if err := takeControl("c1", ":1.alice", 4, false); err != nil {
		t.Fatal(err)
	}
	giveBackDevices("c1", ":1.alice")
	if holdsDevice("c1", ":1.alice", nullKey) == nil {
		t.Error("given the devices of the controller before")
	}
	m.settleReturned()
	if len(revoked) != 1 || len(s.kept(t)) != 0 {
		t.Errorf("revoked %v, in the store %q", revoked, s.kept(t))
	}
}

// Every way a device leaves a session takes it out of the store.
func TestStoreIsEmptiedWithTheSession(t *testing.T) {
	for name, letGo := range map[string]func(*manager, *sessionObject){
		"ReleaseDevice": func(_ *manager, so *sessionObject) {
			so.ReleaseDevice(":1.ctl", 1, 3)
			so.ReleaseDevice(":1.ctl", 1, 7)
		},
		"ReleaseControl":       func(_ *manager, so *sessionObject) { so.ReleaseControl(":1.ctl") },
		"the controller left":  func(m *manager, _ *sessionObject) { m.controllerLeft(":1.ctl") },
		"a forced TakeControl": func(*manager, *sessionObject) { takeControl("c1", ":1.alice", 4, true) },
		"the session's end":    func(*manager, *sessionObject) { endControl("c1") },
		"unplugged": func(m *manager, _ *sessionObject) {
			os.Remove(sysRoot + "/dev/char/1:3")
			os.Remove(sysRoot + "/dev/char/1:7")
			m.dropGoneDevices()
		},
	} {
		t.Run(name, func(t *testing.T) {
			m, so, s := storeWorld(t)
			captureNotes(t)
			captureRevokes(t)
			take(t, ":1.ctl", nullKey, fullKey)
			if got := s.kept(t); len(got) != 2 {
				t.Fatalf("in the store: %q", got)
			}
			letGo(m, so)
			if got := s.kept(t); len(got) != 0 {
				t.Errorf("left in the store: %q", got)
			}
		})
	}
}

// With no $NOTIFY_SOCKET, or one that is nobody's, everything else works
// as it does without.
func TestNoStore(t *testing.T) {
	for _, socket := range []string{"", "vsock:2:1", t.TempDir() + "/gone"} {
		_, so, _ := storeWorld(t)
		captureNotes(t)
		revoked := captureRevokes(t)
		useStore(t, socket)
		take(t, ":1.ctl", nullKey)
		if err := so.ReleaseDevice(":1.ctl", 1, 3); err != nil {
			t.Error(err)
		}
		if len(revoked) != 1 {
			t.Errorf("%q: revoked %v", socket, revoked)
		}
		receiveDevices(nil, nil)
	}
}

// A service manager that does not read keeps nobody waiting, and the
// queue does not grow with each device taken and let go of. Once it reads
// it has what was last said.
func TestStoreDoesNotWait(t *testing.T) {
	sock := filepath.Join(shortDir(t), "n")
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: sock}); err != nil {
		t.Fatal(err)
	}
	useStore(t, sock)
	null := openNull(t)
	defer null.Close()
	name := func(i int) string { return deviceFDName("c1", ":1.5", devKey{13, uint32(i)}, 1) }
	for i := 0; ; i++ { // until the socket is full
		devStore.put(name(i%200), null)
		devStore.mu.Lock()
		full := devStore.sending
		devStore.mu.Unlock()
		if full {
			break
		}
	}
	for range 50 {
		for i := range 20 {
			devStore.put(name(i), null)
		}
	}
	devStore.remove(name(7))
	devStore.mu.Lock()
	if n := len(devStore.queue); n > 2*200 {
		t.Errorf("%d messages wait", n)
	}
	devStore.mu.Unlock()

	kept := map[string]int{}
	if err := unix.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	buf, oob := make([]byte, 4096), make([]byte, 256)
	for {
		devStore.mu.Lock()
		last := !devStore.sending
		devStore.mu.Unlock()
		n, oobn, _, _, err := unix.Recvmsg(fd, buf, oob, unix.MSG_CMSG_CLOEXEC)
		if err == unix.EAGAIN {
			if last {
				break
			}
			_, _ = unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 100)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		msg := process.ParseNotifyMessage(buf[:n])
		if msg.FDStoreRemove {
			delete(kept, msg.FDName)
			continue
		}
		c, err := unix.ParseSocketControlMessage(oob[:oobn])
		if err != nil || len(c) != 1 {
			t.Fatalf("%q without a descriptor: %v", buf[:n], err)
		}
		got, _ := unix.ParseUnixRights(&c[0])
		for _, g := range got {
			unix.Close(g)
		}
		kept[msg.FDName]++
	}
	for i := range 20 {
		if want := 1; i == 7 && kept[name(i)] != 0 || i != 7 && kept[name(i)] != want {
			t.Errorf("device %d kept %d times", i, kept[name(i)])
		}
	}
}

func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "fds")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestStoreIsBounded(t *testing.T) {
	_, _, s := storeWorld(t)
	prev := logindLogf
	var said []string
	logindLogf = func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }
	t.Cleanup(func() { logindLogf = prev })
	for i := range maxStoredDevices + 10 {
		f, err := os.Open("/dev/null") // each its own: a copy takes no second place
		if err != nil {
			t.Fatal(err)
		}
		devStore.put(deviceFDName("c1", ":1.5", devKey{13, uint32(i)}, 1), f)
		f.Close()
	}
	if n := len(s.kept(t)); n != maxStoredDevices {
		t.Errorf("%d kept, want %d", n, maxStoredDevices)
	}
	if len(said) != 1 {
		t.Errorf("said %q, want it once", said)
	}
}

func TestDeviceFDName(t *testing.T) {
	name := deviceFDName("c-1", ":1.42", devKey{13, 64}, 99)
	if !process.ValidFDName(name) {
		t.Errorf("%q is not a name slinit takes", name)
	}
	d, ok := parseDeviceFDName(name)
	if want := (storedDevice{name: name, session: "c-1", controller: ":1.42", key: devKey{13, 64}, ident: 99}); !ok || d != want {
		t.Errorf("%q read as %+v", name, d)
	}
	for _, bad := range []string{"", "stored", "device", name + "/", name + "/x", strings.Replace(name, "13", "013", 1),
		strings.Replace(name, "13", "+13", 1), strings.Replace(name, "c-1", "..", 1), strings.Replace(name, "c-1", "", 1),
		strings.Replace(name, "99", "-1", 1), strings.TrimSuffix(name, "1.42"), "x" + name,
		strings.Replace(name, "64", "4294967360", 1)} {
		if _, ok := parseDeviceFDName(bad); ok {
			t.Errorf("%q was read as a device", bad)
		}
	}
	for _, c := range []string{"", ":", "org.example", ":1:2", ":1/2", ":1 2", ":" + strings.Repeat("9", 300)} {
		if n := deviceFDName("c1", c, nullKey, 1); n != "" {
			t.Errorf("controller %q named %q", c, n)
		}
	}
}

// The descriptors passed to a new process, as slinit passes them, and
// only to the process they are for.
func TestPassedFDs(t *testing.T) {
	if os.Getenv("SLINIT_LOGIND_PASSED") != "" {
		if os.Getenv("SLINIT_LOGIND_PASSED") == "mine" {
			os.Setenv("LISTEN_PID", fmt.Sprint(os.Getpid()))
		}
		fds, names := passedFDs()
		cloexec := true
		for _, fd := range fds {
			fl, err := unix.FcntlInt(uintptr(fd), unix.F_GETFD, 0)
			cloexec = cloexec && err == nil && fl&unix.FD_CLOEXEC != 0
		}
		fmt.Printf("got %v %q %v %q\n", fds, names, cloexec, os.Getenv("LISTEN_FDS")+os.Getenv("LISTEN_PID")+os.Getenv("LISTEN_FDNAMES"))
		os.Exit(0)
	}
	null := openNull(t)
	defer null.Close()
	for who, want := range map[string]string{
		"mine":    `got [3 4] ["a" "b/c"] true ""`,
		"another": `got [] [] true ""`,
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestPassedFDs$")
		cmd.ExtraFiles = []*os.File{null, null}
		cmd.Env = append(os.Environ(), "SLINIT_LOGIND_PASSED="+who, "LISTEN_FDS=2", "LISTEN_PID=1", "LISTEN_FDNAMES=a:b/c")
		out, err := cmd.Output()
		if err != nil || !strings.Contains(string(out), want) {
			t.Errorf("%s: %v %q, want %q", who, err, out, want)
		}
	}
}
