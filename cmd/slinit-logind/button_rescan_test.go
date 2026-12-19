package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// fakeInput makes the input devices FIFOs that answer for codes, and
// returns a function that writes events to the n-th. opens counts the
// opens of each path.
type fakeInput struct {
	dir   string
	opens map[string]*atomic.Int32
	w     []*os.File
}

func newFakeInput(t *testing.T, n int, codes ...uint16) *fakeInput {
	t.Helper()
	in := &fakeInput{dir: t.TempDir(), opens: map[string]*atomic.Int32{}}
	for i := 0; i < n; i++ {
		in.opens[in.plug(t)] = &atomic.Int32{}
	}
	prevGlob, prevOpen, prevHas, prevEvery := inputDevGlob, openInput, hasEventCode, buttonRescanEvery
	inputDevGlob = filepath.Join(in.dir, "event*")
	openInput = func(p string) (*os.File, error) {
		if c := in.opens[p]; c != nil {
			c.Add(1)
		}
		return prevOpen(p)
	}
	hasEventCode = func(_ *os.File, typ, code uint16) bool {
		for _, c := range codes {
			if typ == evKey && c == code {
				return true
			}
		}
		return false
	}
	buttonRescanEvery = 0 // at every turn of the loop
	t.Cleanup(func() {
		inputDevGlob, openInput, hasEventCode, buttonRescanEvery = prevGlob, prevOpen, prevHas, prevEvery
	})
	return in
}

// plug adds the next device and returns its path.
func (in *fakeInput) plug(t *testing.T) string {
	t.Helper()
	p := filepath.Join(in.dir, "event"+string(rune('0'+len(in.w))))
	if err := unix.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
	// Read-write: a FIFO with no reader yet would not open for writing.
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	in.w = append(in.w, f)
	return p
}

func (in *fakeInput) key(t *testing.T, dev int, code uint16, value int32) {
	t.Helper()
	ev := evdevEvent{Type: evKey, Code: code, Value: value}
	b := unsafe.Slice((*byte)(unsafe.Pointer(&ev)), evdevEventSize)
	if _, err := in.w[dev].Write(b); err != nil {
		t.Fatal(err)
	}
}

// drained reports whether everything written to the device was read.
func (in *fakeInput) drained(t *testing.T, dev int) bool {
	t.Helper()
	n, err := unix.IoctlGetInt(int(in.w[dev].Fd()), unix.TIOCINQ)
	if err != nil {
		t.Fatal(err)
	}
	return n == 0
}

// startWatcher runs the loop itself and ends it with the test, before
// the seams it uses are put back.
func startWatcher(t *testing.T, w *buttonWatcher) {
	t.Helper()
	w.done = make(chan struct{})
	go func() { defer close(w.done); w.run() }()
	t.Cleanup(w.Stop)
}

// The routine rescan closed every device and opened it again: the
// modifiers held for Ctrl+Alt+Shift+Esc were forgotten, and a release
// queued at that moment was thrown away, so that a short press of the
// power key could run its long-press action five seconds later. A device
// held is kept.
func TestRescanKeepsHeldDevices(t *testing.T) {
	in := newFakeInput(t, 1, keyPower, keyEsc)
	var sak atomic.Int32
	sakHook = func(string) { sak.Add(1) }
	t.Cleanup(func() { sakHook = nil })
	onSeat0(t)
	cfg := defaultButtonConfig()
	cfg.PowerKey = actionSuspend
	cfg.SecureAttentionKey = actionSecureAttentionKey
	w, log := watcherWithStub(t, cfg)
	startWatcher(t, w)

	// Each key goes out alone, and the next only after the loop has
	// turned, rescan included: the power key, which acts on key-down,
	// says it has.
	turns := 0
	turn := func() {
		t.Helper()
		turns++
		in.key(t, 0, keyPower, 1)
		waitUntil(t, 10*time.Second, "the loop to read the power key", func() bool {
			return strings.Count(calls(t, log), "suspend") >= turns
		})
	}
	turn()
	for _, k := range []uint16{keyLeftCtrl, keyLeftAlt, keyLeftShift} {
		in.key(t, 0, k, 1)
		turn()
	}
	in.key(t, 0, keyEsc, 1)
	turn()
	if n := sak.Load(); n != 1 {
		t.Errorf("SecureAttentionKey emitted %d times with a rescan between the keys, want 1", n)
	}
	for p, n := range in.opens {
		if n.Load() != 1 {
			t.Errorf("%s opened %d times by the rescans, want 1", p, n.Load())
		}
	}
}

// Two keyboards have a power key each (systemd bea4920bef): a press on
// one is neither ended by a release on the other nor forgotten when the
// other's events are dropped.
func TestLongPressIsPerDevice(t *testing.T) {
	prev := longPressDuration
	longPressDuration = time.Hour
	t.Cleanup(func() { longPressDuration = prev })
	cfg := defaultButtonConfig()
	cfg.SuspendKey = actionSuspend
	cfg.SuspendKeyLongPress = actionHibernate
	w, log := watcherWithStub(t, cfg)
	defer w.forgetPresses()

	w.dev = 3
	w.handle(evKey, keySleep, 1)
	w.dev = 4
	w.handle(evKey, keySleep, 0)
	if got := calls(t, log); got != "" {
		t.Errorf("a release on another keyboard ended the press: %q", got)
	}
	w.handle(evSyn, synDropped, 0)
	w.dev = 3
	w.handle(evKey, keySleep, 0)
	if got := calls(t, log); !strings.Contains(got, " mem") {
		t.Errorf("the press was lost with another keyboard's: %q", got)
	}
}

// A device plugged in is followed when the uevent says so, not at the
// next routine rescan, whether or not another is followed already: the
// power key of a keyboard just plugged in did nothing for ten seconds.
func TestPluggedInDeviceIsFollowedAtOnce(t *testing.T) {
	for _, others := range []int{0, 1} {
		t.Run(fmt.Sprintf("%d others", others), func(t *testing.T) {
			in := newFakeInput(t, others, keyPower)
			buttonRescanEvery = time.Hour
			cfg := defaultButtonConfig()
			cfg.PowerKey = actionSuspend
			w, log := watcherWithStub(t, cfg)
			w.m.lidWatcher.Store(w)
			// A node that cannot be opened says when the first scan,
			// whose list is made by then, is under way.
			decoy := filepath.Join(in.dir, "eventx")
			if err := os.WriteFile(decoy, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			scanned := make(chan struct{})
			var once sync.Once
			open := openInput
			openInput = func(p string) (*os.File, error) {
				if p == decoy {
					once.Do(func() { close(scanned) })
					return nil, os.ErrPermission
				}
				return open(p)
			}
			startWatcher(t, w)
			<-scanned
			in.plug(t)
			seen := strings.Count(calls(t, log), "suspend")
			in.key(t, others, keyPower, 1)

			ueventPipe(t, w.m)(kernelMsg("add", "input", "MAJOR=13", "MINOR=70"))
			waitUntil(t, 10*time.Second, "the new device's key", func() bool {
				return strings.Count(calls(t, log), "suspend") > seen
			})
		})
	}
}

// Ctrl and Alt already down when the device is opened: their press is
// never reported, and Shift and Esc must still complete the sequence.
func TestModifiersHeldWhenTheDeviceIsOpened(t *testing.T) {
	in := newFakeInput(t, 1, keyEsc)
	prev := keysDown
	keysDown = func(*os.File) []byte {
		b := make([]byte, evBitmapBytes)
		b[keyLeftCtrl/8] |= 1 << (keyLeftCtrl % 8)
		b[keyRightAlt/8] |= 1 << (keyRightAlt % 8)
		return b
	}
	t.Cleanup(func() { keysDown = prev })
	var sak atomic.Int32
	sakHook = func(string) { sak.Add(1) }
	t.Cleanup(func() { sakHook = nil })
	onSeat0(t)
	cfg := defaultButtonConfig()
	cfg.SecureAttentionKey = actionSecureAttentionKey
	w, _ := watcherWithStub(t, cfg)
	startWatcher(t, w)
	in.key(t, 0, keyEsc, 1)
	in.key(t, 0, keyLeftShift, 1)
	in.key(t, 0, keyEsc, 1)
	waitUntil(t, 10*time.Second, "SecureAttentionKey", func() bool { return sak.Load() > 0 })
	if n := sak.Load(); n != 1 {
		t.Errorf("emitted %d times, want 1 (the first Esc came without Shift)", n)
	}
}
