package main

import (
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// A keyboard with a power key sent the daemon every key typed on it. It is
// asked for the keys that have an action, and for the modifiers only with
// a Secure Attention Key to notice.
func TestEventMaskHoldsOnlyWhatHasAnAction(t *testing.T) {
	type masks map[uint16][]uint16
	for _, c := range []struct {
		name string
		set  func(*buttonConfig)
		dev  uint16 // a key the device has
		want masks
	}{
		{"power key", func(c *buttonConfig) { c.PowerKey = actionPoweroff }, keyPower,
			masks{evSyn: {evKey, evSW}, evKey: {keyPower, keyPower2}, evSW: nil}},
		{"long press", func(c *buttonConfig) { c.SuspendKeyLongPress = actionHibernate }, keySleep,
			masks{evSyn: {evKey, evSW}, evKey: {keySleep}, evSW: nil}},
		{"other keys", func(c *buttonConfig) { c.HibernateKey, c.RebootKey = actionHibernate, actionReboot }, keyRestart,
			masks{evSyn: {evKey, evSW}, evKey: {keySuspend, keyRestart}, evSW: nil}},
		{"attention key", func(c *buttonConfig) { c.SecureAttentionKey = actionSecureAttentionKey }, keyEsc,
			masks{evSyn: {evKey, evSW}, evKey: append([]uint16{keyEsc}, modifierKeys...), evSW: nil}},
		{"lid and power key", func(c *buttonConfig) { c.LidSwitch, c.PowerKey = actionSuspend, actionPoweroff }, keyPower,
			masks{evSyn: {evKey, evSW}, evKey: {keyPower, keyPower2}, evSW: {swLID, swDOCK}}},
	} {
		in := newFakeInput(t, 1, c.dev)
		got := masks{}
		prev := setEventMask
		setEventMask = func(f *os.File, typ uint16, codes []uint16) error {
			if want := filepath.Join(in.dir, "event0"); f.Name() != want {
				t.Errorf("%s: the mask is set on %s, not %s", c.name, f.Name(), want)
			}
			got[typ] = codes
			return nil
		}
		t.Cleanup(func() { setEventMask = prev })
		cfg := defaultButtonConfig()
		c.set(&cfg)
		w, _ := watcherWithStub(t, cfg)
		if files := w.rescanDevices(); len(files) != 1 {
			t.Fatalf("%s: %d devices followed, want 1", c.name, len(files))
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: masks for %d event types, want %d", c.name, len(got), len(c.want))
		}
		for typ, want := range c.want {
			if !slices.Equal(got[typ], want) {
				t.Errorf("%s: event type %d: codes %v, want %v", c.name, typ, got[typ], want)
			}
		}
		for _, f := range w.held {
			_ = f.Close()
		}
	}
}

// A device that takes no mask (a kernel before 4.4) is followed as it was.
func TestNoEventMaskIsNoError(t *testing.T) {
	newFakeInput(t, 1, keyPower) // a FIFO: ENOTTY
	cfg := defaultButtonConfig()
	cfg.PowerKey = actionPoweroff
	w, _ := watcherWithStub(t, cfg)
	files := w.rescanDevices()
	if len(files) != 1 {
		t.Fatalf("%d devices followed, want 1", len(files))
	}
	if err := setEventMask(files[0], evKey, []uint16{keyPower}); err == nil {
		t.Error("a FIFO took an event mask")
	}
	_ = files[0].Close()
}

func TestEventMaskLayout(t *testing.T) {
	// linux/input.h's, as a C compiler has them.
	if eviocsmask != 0x40104593 || unsafe.Sizeof(inputMask{}) != 16 || unsafe.Offsetof(inputMask{}.codesPtr) != 8 {
		t.Errorf("EVIOCSMASK %#x, struct input_mask of %d bytes", eviocsmask, unsafe.Sizeof(inputMask{}))
	}
	set := eventBits([]uint16{0, 5, 64, keyRestart})
	n := 0
	for _, l := range set {
		n += bits.OnesCount(l)
	}
	if n != 4 || len(set)*int(unsafe.Sizeof(set[0])) != evBitmapBytes {
		t.Errorf("%d bits set in %d longs, want 4", n, len(set))
	}
	for _, c := range []uint16{0, 5, 64, keyRestart} {
		if set[c/bits.UintSize]>>(c%bits.UintSize)&1 != 1 {
			t.Errorf("bit %d is not set", c)
		}
	}
}

// The kernel gives back the mask it was given. Needs an input device this
// user may open.
func TestEventMaskOnADevice(t *testing.T) {
	paths, _ := filepath.Glob("/dev/input/event*")
	for _, p := range paths {
		f, err := openInput(p)
		if err != nil {
			continue
		}
		defer f.Close()
		if err := setEventMask(f, evKey, []uint16{keyPower, keyRestart}); err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		got := make([]byte, evBitmapBytes)
		mask := struct {
			typ, size uint32
			ptr       *byte
			_         [8 - unsafe.Sizeof(uintptr(0))]byte
		}{typ: evKey, size: evBitmapBytes, ptr: &got[0]}
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), iocR('E', 0x92, 16), uintptr(unsafe.Pointer(&mask))); errno != 0 {
			t.Fatalf("%s: EVIOCGMASK: %v", p, errno)
		}
		for code := uint16(0); code < evBitmapBytes*8; code++ {
			if want := code == keyPower || code == keyRestart; bitSet(got, code) != want {
				t.Errorf("%s: key %d in the mask: %v", p, code, !want)
			}
		}
		return
	}
	t.Skip("no input device this user may open")
}
