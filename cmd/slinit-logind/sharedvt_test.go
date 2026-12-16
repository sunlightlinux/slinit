package main

import (
	"os"
	"testing"
)

// A greeter and the user session started from it may share a VT
// (busyReason), and each one's compositor takes control and with it the
// VT (attachVT): VT_PROCESS, KD_GRAPHICS, the keyboard off, the tty
// chowned to the session's user. When the greeter's control goes, its VT
// was put back to text mode, VT_AUTO and root's — under the user session
// still running on it. A file opened twice stands in for the VT: the one
// part of restoreVT that is visible off a real console is its chmod back
// to 0620.
func TestReleasingSharedVTLeavesItToTheOtherSession(t *testing.T) {
	resetDevices()
	t.Cleanup(resetDevices)
	path := t.TempDir() + "/tty1"
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	open := func() *os.File {
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	greeterVT, userVT := open(), open()
	devicesMu.Lock()
	devices["c9"] = &sessionDevices{controlled: true, controller: ":1.greeter", vtnr: 1, vt: heldVT{f: greeterVT, uid: uint32(os.Getuid())}, files: map[devKey]*os.File{}}
	devices["c10"] = &sessionDevices{controlled: true, controller: ":1.kwin", vtnr: 1, vt: heldVT{f: userVT, uid: uint32(os.Getuid())}, files: map[devKey]*os.File{}}
	devicesMu.Unlock()

	releaseControl("c9") // the greeter's compositor exits

	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("tty1 was reset (mode %v) while session c10 still holds it", st.Mode().Perm())
	}
	if _, err := greeterVT.Stat(); err == nil {
		t.Error("the greeter's descriptor of tty1 was kept open")
	}

	releaseControl("c10") // the last holder: now it goes back
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o620 {
		t.Errorf("tty1 mode %v after its last holder let go, want 0620", st.Mode().Perm())
	}
}
