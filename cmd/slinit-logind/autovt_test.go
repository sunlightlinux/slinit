package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeVTs makes openVT open files, recording which, and the terminals in
// used the ones in use; no real terminal is opened.
func fakeVTs(t *testing.T, used ...uint32) (opened *[]uint32) {
	t.Helper()
	dir := t.TempDir()
	opened = &[]uint32{}
	prevOpen, prevState, prevVT := openVT, vtState, currentVT.Load()
	openVT = func(n uint32) (*os.File, error) {
		*opened = append(*opened, n)
		return os.Create(filepath.Join(dir, "tty"))
	}
	vtState = func() (uint16, error) {
		var st uint16
		for _, n := range used {
			st |= 1 << n
		}
		return st, nil
	}
	currentVT.Store(1)
	t.Cleanup(func() { openVT, vtState = prevOpen, prevState; currentVT.Store(prevVT) })
	return opened
}

// A free terminal within NAutoVTs= gets a getty when it is switched to,
// one in use or past it does not, and the reserved one always does.
func TestAutoVT(t *testing.T) {
	opened := fakeVTs(t, 1, 2, 9)
	m := userMgrWorld(t, -1)
	c := recordCtl(t)
	m.buttons.parse("[Login]\nNAutoVTs=3\nReserveVT=9\n", "t")
	if len(m.buttons.Warnings) != 0 {
		t.Errorf("warnings: %v", m.buttons.Warnings)
	}
	if got := managerPropGet(t, m, "NAutoVTs"); got != uint32(3) {
		t.Errorf("NAutoVTs = %v, want 3", got)
	}
	m.prepareAutoVTs()
	if want := []uint32{1, 2, 3, 9}; !slices.Equal(*opened, want) {
		t.Errorf("opened %v, want %v", *opened, want)
	}
	res := m.autoVTs.reserved
	if res == nil {
		t.Fatal("the reserved terminal is not held")
	}
	if _, err := res.Stat(); err != nil {
		t.Errorf("the reserved terminal is not held: %v", err)
	}
	for _, tc := range []struct {
		vt   uint32
		want string
	}{
		{1, ""}, {2, ""}, {3, "start autovt@tty3"}, {4, ""}, {9, "start autovt@tty9"}, {20, ""},
	} {
		before := len(c.get())
		m.foregroundVTSeen(tc.vt)
		m.autoVTs.inflight.Wait()
		if got := strings.Join(c.get()[before:], "; "); got != tc.want {
			t.Errorf("tty%d: %q, want %q", tc.vt, got, tc.want)
		}
	}

	// A session on a terminal has it, whatever it has open.
	putSession(t, SessionRecord{ID: "c1", UserID: 1000, SeatID: "seat0", VTNr: 3})
	before := len(c.get())
	m.foregroundVTSeen(3)
	m.autoVTs.inflight.Wait()
	if got := c.get()[before:]; len(got) != 0 {
		t.Errorf("a getty beside a session on tty3: %v", got)
	}

	// A reload that turns both off lets go of the terminal.
	m.buttons = defaultButtonConfig()
	m.prepareAutoVTs()
	if _, err := res.Stat(); err == nil {
		t.Error("the reserved terminal is still held")
	}
}

// Off by default: nothing opened, nothing started.
func TestAutoVTOffByDefault(t *testing.T) {
	opened := fakeVTs(t)
	c := recordCtl(t)
	m := &manager{buttons: defaultButtonConfig()}
	m.prepareAutoVTs()
	for vt := uint32(1); vt < 12; vt++ {
		m.foregroundVTSeen(vt)
	}
	m.autoVTs.inflight.Wait()
	if len(*opened) != 0 || len(c.get()) != 0 {
		t.Errorf("opened %v, asked for %v; want nothing", *opened, c.get())
	}
}

// A system without an autovt service says so once per terminal.
func TestAutoVTFailureIsSaidOnce(t *testing.T) {
	fakeVTs(t)
	recordCtl(t) // puts runSlinitctl back
	runSlinitctl = func(...string) error { return errors.New("service description not found") }
	var lines []string
	prev := logindLogf
	logindLogf = func(format string, _ ...any) { lines = append(lines, format) }
	t.Cleanup(func() { logindLogf = prev })
	m := &manager{buttons: defaultButtonConfig()}
	m.buttons.NAutoVTs = 3
	for range 3 {
		m.spawnAutoVT(3)
		m.autoVTs.inflight.Wait()
	}
	if len(lines) != 1 {
		t.Errorf("%d lines for three tries, want 1", len(lines))
	}
}
