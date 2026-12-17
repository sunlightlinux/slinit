// The VT of a session that has a controller, held the way systemd-logind
// holds it (session_prepare_vt, session_leave_vt, session_restore_vt).
//
// A Wayland compositor does not touch the VT: it calls TakeControl and
// leaves the VT to logind. slinit-logind used to leave it to nobody, so
// the VT kept whatever mode the display manager had set. On sl-demo1
// SDDM's session helper had put Plasma's VT in VT_PROCESS with its own
// signals; "Switch User" asked the kernel for another VT, the kernel
// signalled the helper to release this one, and the release never came.
// The new greeter's X server sat in VT_WAITACTIVE for good, and KWin
// kept DRM master besides, so it could not have drawn anyway.
//
// So, from TakeControl until control is released, the VT is ours:
// VT_PROCESS with a real-time release signal, KD_GRAPHICS, and the
// console keyboard off so keystrokes reach only the compositor. When the
// kernel asks to leave, the session's devices are paused — DRM master
// dropped, input revoked, the controller told with PauseDevice — and the
// switch acknowledged. The other half, resuming, follows the foreground
// VT (syncDevicesToVT, from watchActiveVT).
package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// From <linux/kd.h> and <linux/vt.h>.
const (
	kdSetMode  = 0x4B3A
	kdText     = 0x00
	kdGraphics = 0x01
	kdSkbMode  = 0x4B45
	kXlate     = 0x01
	kUnicode   = 0x03
	kOff       = 0x04
	vtGetMode  = 0x5601
	vtSetMode  = 0x5602
	vtRelDisp  = 0x5605
	vtAuto     = 0x00
	vtProcess  = 0x01
)

// The release and acquire signals. systemd uses glibc's SIGRTMIN and
// SIGRTMIN+1, 34 and 35, but the kernel sends whatever the VT is set to,
// and Go reserves 32 to 34: signal.Notify on 34 does nothing, without an
// error, and the runtime then dies of the signal. That is how the first
// build of this killed slinit-logind on every Switch User. 35 and 36 are
// the first two Go delivers; TestVTSignalsAreDelivered sends them.
var (
	vtRelSig = syscall.Signal(35)
	vtAcqSig = syscall.Signal(36)
)

// vtHandling is set by main for the system instance only, so a user
// instance and the tests never change a VT's mode.
var vtHandling bool

// vtModeArg is struct vt_mode.
type vtModeArg struct {
	mode   int8
	waitv  int8
	relsig int16
	acqsig int16
	frsig  int16
}

// ioctlInt, setVTMode, getVTMode and openVT are variables for the tests,
// which have no VT.
var ioctlInt = func(f *os.File, req, arg uintptr) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), req, arg); errno != 0 {
		return errno
	}
	return nil
}

func vtModeIoctl(f *os.File, req uintptr, arg *vtModeArg) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, f.Fd(), req, uintptr(unsafe.Pointer(arg))); errno != 0 {
		return errno
	}
	return nil
}

var setVTMode = func(f *os.File, mode int8, rel, acq syscall.Signal) error {
	return vtModeIoctl(f, vtSetMode, &vtModeArg{mode: mode, relsig: int16(rel), acqsig: int16(acq)})
}

var getVTMode = func(f *os.File) (vtModeArg, error) {
	var arg vtModeArg
	err := vtModeIoctl(f, vtGetMode, &arg)
	return arg, err
}

var openVT = func(vtnr uint32) (*os.File, error) {
	return os.OpenFile("/dev/tty"+strconv.FormatUint(uint64(vtnr), 10),
		os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
}

// chownVT gives a VT to a user; a variable for the tests, which are not
// root.
var chownVT = func(f *os.File, uid uint32) error { return f.Chown(int(uid), -1) }

// vtIsLogins reports whether f is the terminal of rec's own text login:
// opened as one, and given to its user by login(1).
func vtIsLogins(f *os.File, rec SessionRecord) bool {
	typ := rec.Type
	if rec.TypeChanged {
		typ = rec.OriginalType // a compositor was in control already
	}
	return typ == "tty" && vtOwnedBy(f, rec.UserID)
}

// heldVT is a session's VT as held for its controller.
type heldVT struct {
	f *os.File
	// uid is the user the VT was given to with it, and back the one it
	// goes to when the controller lets go of it and the session goes
	// on: the same for a text login's own terminal, else root.
	uid, back uint32
}

// openSessionVT opens the session's VT without changing it.
func openSessionVT(rec SessionRecord) (heldVT, error) {
	f, err := openVT(rec.VTNr)
	if err != nil {
		return heldVT{}, err
	}
	vt := heldVT{f: f, uid: rec.UserID}
	switch {
	case rec.Controller != "":
		// Taken before, so the owner it has now may be our doing.
		vt.back = rec.VTBack
	case vtIsLogins(f, rec):
		vt.back = rec.UserID
	}
	return vt, nil
}

// retakeVT takes back the VT of a controller from before a restart of
// this daemon. Only one that nobody answers for is set up again: still
// waiting for the signal of the daemon that is gone, or put back to
// automatic by the kernel since, which found it gone. Any other mode is
// the controller's own: X sets its own release signal once it has
// control, and replacing that would leave it reading the keyboard behind
// the next session, its release signal sent to us. systemd never sets
// the VT up again here, for that reason (session_load). The VT is held
// all the same, as it was before the restart, to be put back when the
// controller goes.
func retakeVT(rec SessionRecord) (heldVT, error) {
	vt, err := openSessionVT(rec)
	if err != nil {
		return vt, err
	}
	if unanswered, _ := vtUnanswered(vt.f); !unanswered {
		return vt, nil
	}
	return setupVT(vt, rec.VTNr)
}

// vtUnanswered reports whether the VT is in the mode a daemon that is gone
// left, or the kernel after it. One whose mode cannot be read is not said
// to be. auto says it was the kernel.
func vtUnanswered(f *os.File) (unanswered, auto bool) {
	mode, err := getVTMode(f)
	if err != nil {
		return false, false
	}
	auto = mode.mode == vtAuto
	return auto || mode.mode == vtProcess && mode.relsig == int16(vtRelSig), auto
}

// restoreLeftVT puts back the VT of a controller that went away while no
// daemon ran: in graphics mode with its keyboard off, it would be a dead
// screen to whoever comes to it. uid is who gets it. Nothing is changed
// if another controls the session or holds the VT by now, if the VT is in
// a mode somebody else set, or if the record of another session on it
// names a controller: that one may be alive and about to be adopted, and
// when it is not, its own turn puts the VT back.
//
// In automatic mode the kernel has reset the VT already, and somebody may
// be using it since. Only its owner is put right then, and not if another
// session is on it.
func restoreLeftVT(rec SessionRecord, uid uint32) {
	if !vtHandling || rec.Controller == "" || rec.VTNr == 0 || rec.SeatID == "" {
		return
	}
	shared := false
	for _, r := range loadSessionRecords() {
		if r.ID == rec.ID || r.VTNr != rec.VTNr || r.SeatID != rec.SeatID {
			continue
		}
		if r.Controller != "" {
			return
		}
		shared = true
	}
	devicesMu.Lock()
	defer devicesMu.Unlock()
	if devices[rec.ID] != nil || vtHolderLocked(rec.ID, rec.VTNr) != nil {
		return
	}
	vt, err := openSessionVT(rec)
	if err != nil {
		return
	}
	unanswered, auto := vtUnanswered(vt.f)
	if !unanswered || auto && shared {
		_ = vt.f.Close()
		return
	}
	vt.back = uid
	if auto {
		giveVTBack(vt)
		_ = vt.f.Close()
		return
	}
	restoreVT(vt, rec.VTNr)
}

// prepareVT takes the session's VT for its controller. On failure the VT
// is put back as it was found as far as it can be.
func prepareVT(rec SessionRecord) (heldVT, error) {
	vt, err := openSessionVT(rec)
	if err != nil {
		return vt, err
	}
	return setupVT(vt, rec.VTNr)
}

func setupVT(vt heldVT, vtnr uint32) (heldVT, error) {
	f := vt.f
	step := func(what string, err error) error {
		if err == nil {
			return nil
		}
		restoreVT(vt, vtnr)
		return fmt.Errorf("%s: %w", what, err)
	}
	if err := step("chown", chownVT(f, vt.uid)); err != nil {
		return heldVT{}, err
	}
	if err := step("KDSKBMODE K_OFF", ioctlInt(f, kdSkbMode, kOff)); err != nil {
		return heldVT{}, err
	}
	if err := step("KDSETMODE KD_GRAPHICS", ioctlInt(f, kdSetMode, kdGraphics)); err != nil {
		return heldVT{}, err
	}
	// VT_AUTO does not work with KD_GRAPHICS: nothing would ever let
	// the VT go. Hence VT_PROCESS, acknowledged in leaveVT.
	if err := step("VT_SETMODE VT_PROCESS", setVTMode(f, vtProcess, vtRelSig, vtAcqSig)); err != nil {
		return heldVT{}, err
	}
	return vt, nil
}

// restoreVT puts a VT back in text mode with automatic switching, gives
// it to its next owner, and closes it. A VT whose descriptor was hung up
// answers EIO; it is retried through a fresh one, as systemd does.
func restoreVT(vt heldVT, vtnr uint32) {
	if err := resetVT(vt.f); errors.Is(err, unix.EIO) {
		if g, err := openVT(vtnr); err == nil {
			_ = resetVT(g)
			_ = g.Close()
		}
	}
	giveVTBack(vt)
	_ = vt.f.Close()
}

// giveVTBack gives the VT to its next owner. Not if it has passed to
// somebody else since: it is not ours to give then.
func giveVTBack(vt heldVT) {
	if vtOwnedBy(vt.f, vt.uid) {
		_ = chownVT(vt.f, vt.back)
		_ = vt.f.Chmod(0620)
	}
}

func vtOwnedBy(f *os.File, uid uint32) bool {
	var st unix.Stat_t
	return unix.Fstat(int(f.Fd()), &st) == nil && st.Uid == uid
}

func resetVT(f *os.File) error {
	err := ioctlInt(f, kdSetMode, kdText)
	kb := uintptr(kXlate)
	if b, rerr := os.ReadFile("/sys/module/vt/parameters/default_utf8"); rerr != nil || strings.TrimSpace(string(b)) != "0" {
		kb = kUnicode
	}
	_ = ioctlInt(f, kdSkbMode, kb)
	_ = setVTMode(f, vtAuto, 0, 0)
	return err
}

// releaseVT acknowledges the kernel's request to switch away from vtnr,
// retrying through a fresh descriptor if f was hung up.
func releaseVT(f *os.File, vtnr uint32) error {
	err := ioctlInt(f, vtRelDisp, 1)
	if errors.Is(err, unix.EIO) {
		var g *os.File
		if g, err = openVT(vtnr); err == nil {
			err = ioctlInt(g, vtRelDisp, 1)
			_ = g.Close()
		}
	}
	return err
}

// startVTSignals answers the kernel's VT switch requests for the life of
// the daemon. It subscribes before returning, so no VT can be set to
// signal this process before something listens: a lost release signal
// leaves the switch waiting for good. Acquire signals are taken and
// dropped: systemd ignores them too, the switch completes without an
// acknowledgement, and resuming follows the foreground VT instead.
func (m *manager) startVTSignals() {
	ch := make(chan os.Signal, 8)
	signal.Notify(ch, vtRelSig, vtAcqSig)
	go func() {
		for sig := range ch {
			if sig == vtRelSig {
				m.leaveVT()
			}
		}
	}()
}

// leaveVT pauses the devices of the sessions on the foreground VT and lets
// the kernel switch away from it. A release request for a VT no session
// holds is acknowledged anyway and the VT reset, or the seat would be
// stuck on it, as systemd's manager_vt_switch reasons.
func (m *manager) leaveVT() {
	vt, ok := readForegroundVT()
	if !ok {
		return
	}
	devicesMu.Lock()
	// A greeter and the session started from it can share the VT.
	var here []string
	for id, sd := range devices {
		if sd.vt.f != nil && sd.vtnr == vt {
			here = append(here, id)
		}
	}
	for _, id := range here {
		queueDevNotesLocked(pauseDevicesLocked(id, devices[id]))
	}
	// Before the VT goes, as systemd does: see devNotes.
	m.sendDevNotes()
	if len(here) > 0 {
		if err := releaseVT(devices[here[0]].vt.f, vt); err != nil {
			// The switch is not happening; do not leave the
			// session that stays in front without its devices.
			m.dbgf("session %s: VT_RELDISP on tty%d: %v", here[0], vt, err)
			for _, id := range here {
				queueDevNotesLocked(resumeDevicesLocked(id, devices[id]))
			}
		} else {
			m.dbgf("session %s: leaving tty%d, its devices are paused", strings.Join(here, ", "), vt)
		}
	}
	devicesMu.Unlock()
	m.sendDevNotes()

	if len(here) == 0 {
		m.dbgf("release request for tty%d, which no session holds; releasing it", vt)
		if f, err := openVT(vt); err == nil {
			// Only if it was being left: otherwise the VT is
			// somebody's who has it set up as they want it
			// (systemd's vt_release returns here too).
			if err := ioctlInt(f, vtRelDisp, 1); err != nil {
				m.dbgf("VT_RELDISP on tty%d: %v; left as it is", vt, err)
			} else {
				_ = resetVT(f)
				_ = chownVT(f, 0)
				_ = f.Chmod(0620)
			}
			_ = f.Close()
		}
	}
}
