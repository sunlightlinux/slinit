package main

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// fakeVT stands in for a VT: a file, owned by whoever runs the test, and
// the state the ioctls would change.
type fakeVT struct {
	mode    vtModeArg
	kd, kb  uintptr
	reldisp error    // what VT_RELDISP answers
	chowned []uint32 // what it was given to, in order
}

const sigusr1 = int16(syscall.SIGUSR1)

// asLeft is a VT as a daemon leaves it that dies with a controller.
func asLeft() *fakeVT {
	return &fakeVT{mode: vtModeArg{mode: vtProcess, relsig: int16(vtRelSig), acqsig: int16(vtAcqSig)}, kd: kdGraphics, kb: kOff}
}

func (v *fakeVT) install(t *testing.T) *fakeVT {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tty4")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pOpen, pInt, pSet, pGet, pChown, pHandling, pFront := openVT, ioctlInt, setVTMode, getVTMode, chownVT, vtHandling, readForegroundVT
	t.Cleanup(func() {
		resetDevices() // through the fakes
		openVT, ioctlInt, setVTMode, getVTMode, chownVT, vtHandling, readForegroundVT = pOpen, pInt, pSet, pGet, pChown, pHandling, pFront
	})
	openVT = func(uint32) (*os.File, error) { return os.OpenFile(path, os.O_RDWR, 0) }
	ioctlInt = func(_ *os.File, req, arg uintptr) error {
		switch req {
		case kdSetMode:
			v.kd = arg
		case kdSkbMode:
			v.kb = arg
		case vtRelDisp:
			return v.reldisp
		}
		return nil
	}
	setVTMode = func(_ *os.File, mode int8, rel, acq syscall.Signal) error {
		v.mode = vtModeArg{mode: mode, relsig: int16(rel), acqsig: int16(acq)}
		return nil
	}
	getVTMode = func(*os.File) (vtModeArg, error) { return v.mode, nil }
	chownVT = func(_ *os.File, uid uint32) error { v.chowned = append(v.chowned, uid); return nil }
	vtHandling = true
	readForegroundVT = func() (uint32, bool) { return 4, true }
	return v
}

func (v *fakeVT) ours() bool {
	return v.mode.mode == vtProcess && v.mode.relsig == int16(vtRelSig) && v.kd == kdGraphics && v.kb == kOff
}

func (v *fakeVT) reset() bool { return v.mode.mode == vtAuto && v.kd == kdText && v.kb != kOff }

// aside is an owner the fake VT does not have.
func aside() uint32 { return uint32(os.Getuid()) + 1 }

// leftBehind is session c1 as a daemon that died left it: a text login on
// tty4 with a Wayland compositor in control.
func leftBehind(t *testing.T) *manager {
	t.Helper()
	resetDevices()
	me := uint32(os.Getuid())
	m := setterWorld(t, SessionRecord{ID: "c1", UserID: me, SeatID: "seat0", VTNr: 4,
		Type: "wayland", TypeChanged: true, OriginalType: "tty",
		Controller: ":1.ctl", ControllerPIDFDID: 77, VTBack: me})
	isControllerFn = isController
	owners(t, map[string]nameOwner{":1.ctl": {me, 77}})
	return m
}

// A controller may set the VT up its own way once it has control, and X
// does: it answers the release signal itself and stops reading the
// keyboard then. A restarted daemon that put its own signal there would
// have X read on behind the next greeter. It takes over only a VT that
// nobody answers for.
func TestAdoptionLeavesAControllersOwnVTMode(t *testing.T) {
	x := vtModeArg{mode: vtProcess, relsig: sigusr1, acqsig: sigusr1}
	for _, c := range []struct {
		name string
		vt   *fakeVT
		take bool
	}{
		{"the dead daemon's", asLeft(), true},
		{"reset by the kernel", &fakeVT{mode: vtModeArg{mode: vtAuto}, kd: kdText, kb: kUnicode}, true},
		{"X's", &fakeVT{mode: x, kd: kdGraphics, kb: kOff}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := leftBehind(t)
			vt := c.vt.install(t)
			before := *vt
			m.adoptControllers()
			if !isController("c1", ":1.ctl") {
				t.Fatal("not adopted")
			}
			if c.take {
				if !vt.ours() {
					t.Errorf("the VT is not held: %+v", *vt)
				}
			} else if vt.mode != before.mode || vt.kd != before.kd || vt.kb != before.kb || len(vt.chowned) != 0 {
				t.Errorf("the controller's VT was changed: %+v, was %+v", *vt, before)
			}
			// Either way it is put back when the controller goes.
			m.controllerLeft(":1.ctl")
			if !vt.reset() {
				t.Errorf("the VT was not put back: %+v", *vt)
			}
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		m := leftBehind(t)
		vt := asLeft().install(t)
		vt.kb = 99
		getVTMode = func(*os.File) (vtModeArg, error) { return vtModeArg{}, unix.EIO }
		m.adoptControllers()
		if vt.kb != 99 {
			t.Error("a VT whose mode is not known was set up again")
		}
	})
}

// A controller that died while no daemon ran has nobody to put its VT
// back but the next daemon.
func TestVTOfAControllerGoneMeanwhile(t *testing.T) {
	me := uint32(os.Getuid())
	gone := func(m *manager) { m.adoptControllers() }
	ended := func(m *manager) {
		if err := m.endSession("c1", false); err != nil {
			panic(err)
		}
	}
	x := &fakeVT{mode: vtModeArg{mode: vtProcess, relsig: sigusr1}, kd: kdGraphics, kb: kOff}
	for _, c := range []struct {
		name  string
		vt    *fakeVT
		act   func(*manager)
		reset bool
		to    uint32
	}{
		{"the compositor", asLeft(), gone, true, me},
		{"the session too", asLeft(), ended, true, 0},
		{"somebody else's VT by now", x, gone, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := leftBehind(t)
			owners(t, nil)
			vt := c.vt.install(t)
			c.act(m)
			if vt.reset() != c.reset {
				t.Errorf("VT %+v, want reset %v", *vt, c.reset)
			}
			if c.reset && (len(vt.chowned) != 1 || vt.chowned[0] != c.to) {
				t.Errorf("the VT went to %v, want %d", vt.chowned, c.to)
			}
		})
	}
	t.Run("another session holds it", func(t *testing.T) {
		m := leftBehind(t)
		owners(t, nil)
		vt := asLeft().install(t)
		devicesMu.Lock()
		f, _ := openVT(4)
		devices["c2"] = &sessionDevices{controlled: true, controller: ":1.20", vtnr: 4, vt: heldVT{f: f}, files: map[devKey]*os.File{}}
		devicesMu.Unlock()
		m.adoptControllers()
		if !vt.ours() || len(vt.chowned) != 0 {
			t.Errorf("the other session's VT was changed: %+v", *vt)
		}
	})
}

// Where another session is on the VT, or the kernel has reset it, less is
// done, or nothing.
func TestVTLeftWithOthersAbout(t *testing.T) {
	me := uint32(os.Getuid())
	auto := func() *fakeVT { return &fakeVT{mode: vtModeArg{mode: vtAuto}, kd: kdGraphics, kb: kOff} }
	for _, c := range []struct {
		name   string
		vt     *fakeVT
		other  *SessionRecord
		reset  bool
		chowns int
	}{
		{"another's controller is recorded", asLeft(), &SessionRecord{ID: "c2", SeatID: "seat0", VTNr: 4, Controller: ":1.two"}, false, 0},
		{"another without one", asLeft(), &SessionRecord{ID: "c2", SeatID: "seat0", VTNr: 4}, true, 1},
		{"another's, on another VT", asLeft(), &SessionRecord{ID: "c2", SeatID: "seat0", VTNr: 5, Controller: ":1.two"}, true, 1},
		{"reset by the kernel, in use since", auto(), nil, false, 1},
		{"reset by the kernel, another session on it", auto(), &SessionRecord{ID: "c2", SeatID: "seat0", VTNr: 4}, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := leftBehind(t)
			if c.other != nil {
				putSession(t, *c.other)
			}
			vt := c.vt.install(t)
			m.adoptController("c1", ":1.ctl", nameOwner{}, false)
			if vt.reset() != c.reset || len(vt.chowned) != c.chowns {
				t.Errorf("VT %+v; want reset %v, given away %d time(s)", *vt, c.reset, c.chowns)
			}
			if len(vt.chowned) == 1 && vt.chowned[0] != me {
				t.Errorf("given to %v, want %d", vt.chowned, me)
			}
		})
	}
}

// The end of a session whose controller is held puts the VT back once.
func TestEndOfAHeldSessionRestoresOnce(t *testing.T) {
	m := leftBehind(t)
	vt := asLeft().install(t)
	m.adoptControllers()
	vt.chowned = nil
	if err := m.endSession("c1", false); err != nil {
		t.Fatal(err)
	}
	if !vt.reset() || len(vt.chowned) != 1 || vt.chowned[0] != 0 {
		t.Errorf("VT %+v, want it reset and given to root once", *vt)
	}
}

// A greeter and the session started from it share a VT: whoever answers
// first, the session has it last, as it did when it took control.
func TestAdoptionKeepsTheOrderOfSessions(t *testing.T) {
	m := leftBehind(t)
	putSession(t, SessionRecord{ID: "c2", UserID: 4242, SeatID: "seat0", VTNr: 4, Type: "wayland",
		Controller: ":1.two", ControllerPIDFDID: 77})
	vt := asLeft().install(t)
	me := uint32(os.Getuid())
	busNameOwner = func(_ *manager, name string, _ time.Duration) (nameOwner, error) {
		if name == ":1.two" {
			return nameOwner{4242, 77}, nil
		}
		// The greeter answers last: long enough for a wrong one to
		// have adopted the other.
		for range 50 {
			if hasController("c2") {
				break
			}
			time.Sleep(time.Millisecond)
		}
		return nameOwner{me, 77}, nil
	}
	m.adoptControllers()
	if n := len(vt.chowned); n != 2 || vt.chowned[0] != me || vt.chowned[1] != 4242 {
		t.Errorf("the VT was given to %v, want the greeter's %d, then the session's 4242", vt.chowned, me)
	}
}

// Whose terminal it was is kept over a restart: by then this daemon has
// given it to the user for the controller, whoever had it before.
func TestVTOwnerSurvivesARestart(t *testing.T) {
	me := uint32(os.Getuid())
	for _, typ := range []string{"tty", "wayland"} {
		want := uint32(0)
		if typ == "tty" {
			want = me
		}
		t.Run(typ, func(t *testing.T) {
			m := leftBehind(t)
			vt := (&fakeVT{kd: kdText, kb: kUnicode}).install(t)
			if err := writeJSONAtomic(sessionFile("c1"), SessionRecord{ID: "c1", UserID: me, SeatID: "seat0", VTNr: 4, Type: typ}); err != nil {
				t.Fatal(err)
			}
			fakeBus(t, map[dbus.Sender]uint32{":1.ctl": me})
			if err := (&sessionObject{m: m, id: "c1"}).TakeControl(":1.ctl", false); err != nil {
				t.Fatal(err)
			}
			if !vt.ours() {
				t.Fatalf("TakeControl did not take the VT: %+v", *vt)
			}
			if got := readRec(t, "c1").VTBack; got != want {
				t.Errorf("recorded that the VT goes back to %d, want %d", got, want)
			}
			// As recorded by a login this process cannot pose as:
			// the record decides, not the owner found now.
			rec := readRec(t, "c1")
			rec.VTBack = 4242
			if err := writeJSONAtomic(sessionFile("c1"), rec); err != nil {
				t.Fatal(err)
			}
			devicesMu.Lock()
			delete(devices, "c1") // the daemon dies: nothing is put back
			devicesMu.Unlock()
			m.adoptControllers()
			vt.chowned = nil
			m.controllerLeft(":1.ctl")
			if len(vt.chowned) != 1 || vt.chowned[0] != 4242 {
				t.Errorf("the VT went to %v, want the recorded 4242", vt.chowned)
			}
			if r := readRec(t, "c1"); r.VTBack != 0 || r.Controller != "" {
				t.Errorf("still recorded after control was given up: %+v", r)
			}
		})
	}
}

// From TakeControl to the compositor's exit: the login's terminal is the
// login's again.
func TestTextLoginGetsItsVTBack(t *testing.T) {
	me := uint32(os.Getuid())
	resetDevices()
	vt := (&fakeVT{kd: kdText}).install(t)
	m := &manager{}
	rec := SessionRecord{ID: "c1", UserID: me, VTNr: 4, Type: "tty"}
	if err := takeControl("c1", ":1.10", 4, false); err != nil {
		t.Fatal(err)
	}
	m.attachVT(":1.10", rec, prepareVT)
	if vtGoesBackTo("c1") != me {
		t.Errorf("the VT is to go back to %d, want %d", vtGoesBackTo("c1"), me)
	}
	releaseControl("c1")
	if len(vt.chowned) != 2 || vt.chowned[1] != me {
		t.Errorf("the VT was given to %v, want %d at the end", vt.chowned, me)
	}
}

// A VT that has passed to somebody else is not given away, to its earlier
// user or to root.
func TestVTOfSomebodyElseIsNotGivenAway(t *testing.T) {
	for _, shared := range []bool{false, true} {
		resetDevices()
		vt := asLeft().install(t)
		f, _ := openVT(4)
		g, _ := openVT(4)
		devicesMu.Lock()
		devices["c1"] = &sessionDevices{controlled: true, controller: ":1.10", vtnr: 4, vt: heldVT{f, aside(), aside()}, files: map[devKey]*os.File{}}
		if shared {
			devices["c2"] = &sessionDevices{controlled: true, controller: ":1.20", vtnr: 4, vt: heldVT{g, 5, 0}, files: map[devKey]*os.File{}}
		}
		devicesMu.Unlock()
		releaseControl("c1")
		if len(vt.chowned) != 0 {
			t.Errorf("shared %v: somebody else's VT was given to %v", shared, vt.chowned)
		}
	}
}

// A release signal for a VT no session holds: the VT is reset only if the
// kernel was waiting for the release.
func TestLeaveVTNobodyHolds(t *testing.T) {
	for _, reldisp := range []error{nil, unix.EINVAL} {
		resetDevices()
		vt := asLeft().install(t)
		vt.reldisp = reldisp
		(&manager{}).leaveVT()
		if left := reldisp == nil; vt.reset() != left || (len(vt.chowned) == 1) != left {
			t.Errorf("VT_RELDISP says %v: VT %+v, want reset %v", reldisp, *vt, left)
		}
	}
}

// What was read before the bus daemon was asked may be stale after.
func TestAdoptionLooksAgain(t *testing.T) {
	who := nameOwner{uint32(os.Getuid()), 77}
	t.Run("another controls it by now", func(t *testing.T) {
		m := leftBehind(t)
		controls(t, "c1", ":1.new")
		m.adoptController("c1", ":1.ctl", nameOwner{}, false)
		if r := readRec(t, "c1"); r.Type != "wayland" {
			t.Errorf("the type went to %q under the new controller", r.Type)
		}
		if !isController("c1", ":1.new") {
			t.Error("the new controller was displaced")
		}
	})
	t.Run("another is recorded", func(t *testing.T) {
		m := leftBehind(t)
		m.adoptController("c1", ":1.old", who, true)
		m.adoptController("c1", ":1.old", nameOwner{}, false)
		if hasController("c1") || readRec(t, "c1").Controller != ":1.ctl" {
			t.Error("a controller the record does not name was acted on")
		}
	})
	t.Run("the session is gone", func(t *testing.T) {
		m := leftBehind(t)
		_ = os.Remove(sessionFile("c1"))
		m.adoptController("c1", ":1.ctl", who, true)
		if hasController("c1") {
			t.Error("a session that is gone has a controller")
		}
	})
}

// Displaced while the bus daemon was asked, a caller is not recorded.
func TestOnlyTheControllerIsRemembered(t *testing.T) {
	m := leftBehind(t)
	controls(t, "c1", ":1.ctl")
	m.rememberController("c1", ":1.displaced", nameOwner{1000, 5})
	if r := readRec(t, "c1"); r.Controller != ":1.ctl" {
		t.Errorf("recorded controller %q, want :1.ctl", r.Controller)
	}
}

// One session's lost answer is asked for again, and does not hold up
// another's.
func TestAdoptionAsksAllAtOnceAndTwice(t *testing.T) {
	m := leftBehind(t)
	me := uint32(os.Getuid())
	putSession(t, SessionRecord{ID: "c2", UserID: me, Type: "tty", Controller: ":1.two", ControllerPIDFDID: 77})
	var mu sync.Mutex
	asked := map[string]int{}
	both := make(chan struct{})
	busNameOwner = func(_ *manager, name string, d time.Duration) (nameOwner, error) {
		if 2*d >= adoptWait {
			t.Errorf("two tries of %v do not fit in the start's wait of %v", d, adoptWait)
		}
		mu.Lock()
		asked[name]++
		first := asked[name] == 1
		if first && len(asked) == 2 {
			close(both)
		}
		mu.Unlock()
		if !first {
			return nameOwner{me, 77}, nil
		}
		select {
		case <-both:
		case <-time.After(10 * time.Second):
			t.Error("the sessions were asked about one after another")
		}
		return nameOwner{}, errors.New("timed out")
	}
	m.adoptControllers()
	if !isController("c1", ":1.ctl") || !isController("c2", ":1.two") {
		t.Errorf("not adopted after a lost answer; asked %v", asked)
	}
}

// The name is taken when the controllers are back, not before.
func TestNameIsTakenAfterAdoption(t *testing.T) {
	addr := dbustest.PrivateBus(t)
	dial := func() *dbus.Conn {
		c, err := dbus.Connect(addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	m, other := &manager{conn: dial()}, dial()
	owned := func() (has bool) {
		if err := other.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, busName).Store(&has); err != nil {
			t.Fatal(err)
		}
		return has
	}
	adopted, done := make(chan struct{}), make(chan error, 1)
	go func() { _, err := m.requestName(adopted); done <- err }()
	time.Sleep(50 * time.Millisecond) // only a wrong one can be seen here
	if owned() {
		t.Error("the name was taken before the controllers were back")
	}
	close(adopted)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !owned() {
		t.Error("the name was not taken")
	}
}

// Everything that has to be watched is, from the start.
func TestStartWatches(t *testing.T) {
	conn, err := dbus.Connect(dbustest.PrivateBus(t))
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{})
	pOpen, pPath := openUeventSocket, activeVTPath
	t.Cleanup(func() { openUeventSocket, activeVTPath = pOpen, pPath })
	openUeventSocket = func() (*os.File, error) { close(opened); return nil, unix.EPROTONOSUPPORT }
	activeVTPath = filepath.Join(t.TempDir(), "none")
	m := setterWorld(t, SessionRecord{ID: "c1"})
	m.conn = conn
	defer func() { conn.Close(); m.watches.Wait() }()
	adopted := m.startWatches()
	for what, ch := range map[string]<-chan struct{}{"controllers": adopted, "uevents": opened} {
		select {
		case <-ch:
		case <-time.After(20 * time.Second):
			t.Errorf("nothing watches the %s", what)
		}
	}
}
