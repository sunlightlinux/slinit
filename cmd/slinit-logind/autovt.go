package main

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Login prompts on demand, systemd-logind's NAutoVTs= and ReserveVT=: a
// terminal that is switched to and that nobody uses gets a getty. systemd
// starts autovt@ttyN.service; here it is the slinit service autovt@ttyN,
// an instance of the template the system provides in the service file
// autovt, or of autovt@.service among the systemd units slinit reads.
//
// Off unless logind.conf asks for it: systemd's default is six terminals
// with the sixth reserved, but a slinit system brings its own gettys up,
// and would get prompts nobody configured.
//
// A terminal held by a getty that is already there, a display server or a
// session is in use and left alone, so the two can be mixed.

// maxAutoVTs is how many terminals VT_GETSTATE can tell about.
const maxAutoVTs = 15

// vtGetState is VT_GETSTATE from <linux/vt.h>.
const vtGetState = 0x5603

// autoVTs is the state the start and a reload share.
type autoVTs struct {
	mu sync.Mutex
	// reserved keeps the reserved terminal in use, so a display server
	// looking for a free one does not take it.
	reserved *os.File
	// failed holds the terminals whose last start failed, logged once.
	failed map[uint32]bool
	// inflight counts the starts under way, for the tests to wait for.
	inflight sync.WaitGroup
}

// vtState is the bitmap of the terminals in use, VT_GETSTATE's v_state.
// It is asked of tty1, as systemd does: asking any terminal makes that
// one look used, and tty1, the console the boot leaves in front, has a
// getty or a display manager of its own. A variable for the tests.
var vtState = func() (uint16, error) {
	f, err := openVT(1)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	// struct vt_stat: v_active, v_signal, v_state.
	var st [3]uint16
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), vtGetState, uintptr(unsafe.Pointer(&st))); errno != 0 {
		return 0, errno
	}
	return st[2], nil
}

// prepareAutoVTs applies NAutoVTs= and ReserveVT=, at the start and on a
// reload: the terminals are opened once, since the kernel does not switch
// to one that was never opened on Ctrl+Alt+F<n>, and the reserved one is
// kept open. Nothing is opened with both off.
func (m *manager) prepareAutoVTs() {
	cfg := m.buttonCfg()
	av := &m.autoVTs
	av.mu.Lock()
	defer av.mu.Unlock()
	av.failed = nil
	if av.reserved != nil {
		_ = av.reserved.Close()
		av.reserved = nil
	}
	if currentVT.Load() == 0 {
		return // no terminals to switch between, as in a container
	}
	for n := uint32(1); n <= cfg.NAutoVTs; n++ {
		f, err := openVT(n)
		if err != nil {
			logindLogf("NAutoVTs: cannot open tty%d: %v", n, err)
			continue
		}
		_ = f.Close()
	}
	if cfg.ReserveVT > 0 {
		f, err := openVT(cfg.ReserveVT)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				logindLogf("ReserveVT: cannot open tty%d: %v", cfg.ReserveVT, err)
			}
			return
		}
		av.reserved = f
	}
}

// spawnAutoVT starts a getty on the terminal that came to the front, when
// the configuration wants one there and the terminal is free: no session
// on it, and nothing that has it open. The reserved one this daemon has
// open itself, so only the session counts there.
// Starting a service that runs already does nothing.
func (m *manager) spawnAutoVT(vt uint32) {
	cfg := m.buttonCfg()
	if vt == 0 || vt > cfg.NAutoVTs && vt != cfg.ReserveVT {
		return
	}
	for _, rec := range loadSessionRecords() {
		if rec.SeatID == "seat0" && rec.VTNr == vt {
			return
		}
	}
	if vt != cfg.ReserveVT {
		used, err := vtState()
		if err != nil {
			m.dbgf("autovt: which terminals are in use: %v", err)
			return
		}
		if used&(1<<vt) != 0 {
			return
		}
	}
	av := &m.autoVTs
	av.inflight.Add(1)
	go func() { // a switch does not wait for PID 1
		defer av.inflight.Done()
		name := fmt.Sprintf("autovt@tty%d", vt)
		err := runSlinitctl("start", name)
		av.mu.Lock()
		defer av.mu.Unlock()
		if err == nil {
			delete(av.failed, vt)
			return
		}
		if !av.failed[vt] {
			if av.failed == nil {
				av.failed = map[uint32]bool{}
			}
			av.failed[vt] = true
			logindLogf("no login prompt on tty%d (%s): %v", vt, name, err)
		}
	}()
}
