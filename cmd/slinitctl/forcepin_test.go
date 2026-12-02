package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// The reply to a load: a service record with handle 7.
var recordReply = []byte{control.RplyServiceRecord, 2, 7, 0, 0, 0, 0}

// --force on a pinned service: the daemon refuses as dinit does, and
// slinitctl unpins it and sends the stop again.
func TestForceStopUnpinsAndRetries(t *testing.T) {
	conn, cmds, _ := fakeSuspendDaemon(t, [][]byte{recordReply,
		{control.RplyPinnedStarted}, {control.RplyACK}, {control.RplyACK}})
	if err := cmdStop(conn, "db", false, true, false, true); err != nil {
		t.Fatal(err)
	}
	want := []uint8{control.CmdLoadService, control.CmdStopService, control.CmdUnpinService, control.CmdStopService}
	if !slices.Equal(*cmds, want) {
		t.Errorf("sent %v, want %v", *cmds, want)
	}
}

// Without --force nothing is unpinned; and when the second stop is
// refused too, the pin is a dependent's, which is said.
func TestForceStopPinHeldByDependent(t *testing.T) {
	conn, cmds, _ := fakeSuspendDaemon(t, [][]byte{recordReply, {control.RplyPinnedStarted}})
	err := cmdStop(conn, "db", false, false, false, true)
	if err == nil || !strings.Contains(err.Error(), "use --force") || len(*cmds) != 2 {
		t.Errorf("without --force: %v, sent %v", err, *cmds)
	}
	conn, _, _ = fakeSuspendDaemon(t, [][]byte{recordReply,
		{control.RplyPinnedStarted}, {control.RplyACK}, {control.RplyPinnedStarted}})
	err = cmdStop(conn, "db", false, true, false, true)
	if err == nil || !strings.Contains(err.Error(), "depending on it that is pinned") {
		t.Errorf("a dependent's pin: %v", err)
	}
}

// status NAME over the read-only socket: find, status, description; no
// PID line, and a note saying what a user does not see.
func TestStatusReadOnly(t *testing.T) {
	status := make([]byte, 14)
	status[0] = byte(2) // STARTED
	status[1] = byte(2)
	desc := append([]byte{control.RplyDescription}, control.EncodeServiceName("Web")...)
	conn, cmds, _ := fakeSuspendDaemon(t, [][]byte{recordReply, append([]byte{control.RplyServiceStatus}, status...), desc})
	var out strings.Builder
	if err := cmdStatusReadOnly(conn, "web", &out); err != nil {
		t.Fatal(err)
	}
	want := []uint8{control.CmdFindService, control.CmdServiceStatus5, control.CmdQueryDescription}
	if !slices.Equal(*cmds, want) {
		t.Errorf("sent %v, want %v", *cmds, want)
	}
	if s := out.String(); !strings.Contains(s, "Description: Web") || strings.Contains(s, "PID:") || !strings.Contains(s, "as a user") {
		t.Errorf("output:\n%s", s)
	}
}
