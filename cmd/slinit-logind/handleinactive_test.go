package main

import (
	"os"
	"strings"
	"testing"
)

// A handle-* lock counts only while its holder's session is in the
// foreground, as systemd's manager_is_inhibited with
// MANAGER_IS_INHIBITED_IGNORE_INACTIVE: a desktop that took
// handle-lid-switch to handle the lid itself does not keep the lid from
// working once another user has switched to their own session. Before,
// it did: nobody handled the lid.

// lidLockWorld is a lid set to suspend, and a handle-lid-switch lock
// held by this test process, the leader of session c1 on VT 2.
func lidLockWorld(t *testing.T, pid uint32) (*buttonWatcher, string, *os.File) {
	t.Helper()
	sessionRoots(t)
	rec := SessionRecord{ID: "c1", UserID: 4242, LeaderPID: uint32(os.Getpid()), SeatID: "seat0", VTNr: 2}
	if err := writeJSONAtomic(sessionFile("c1"), rec); err != nil {
		t.Fatal(err)
	}
	prevVT := currentVT.Load()
	t.Cleanup(func() { currentVT.Store(prevVT) })

	cfg := lidSuspendCfg()
	cfg.HoldoffTimeout = 0
	w, log := watcherWithStub(t, cfg)
	client, _, err := w.m.inhibitors.add("handle-lid-switch", "desktop", "handles the lid", "block", 4242, pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return w, log, client
}

func TestHandleLockOfInactiveSessionIgnored(t *testing.T) {
	w, log, _ := lidLockWorld(t, uint32(os.Getpid()))
	currentVT.Store(1) // another session is in the foreground
	w.handle(evSW, swLID, 1)
	if got := calls(t, log); !strings.Contains(got, "suspend --no-coordination mem") {
		t.Errorf("a background session's handle-lid-switch lock held the lid back; invocations %q", got)
	}
}

func TestHandleLockOfActiveSessionHonoured(t *testing.T) {
	w, log, _ := lidLockWorld(t, uint32(os.Getpid()))
	currentVT.Store(2) // the holder's session is in the foreground
	w.handle(evSW, swLID, 1)
	if got := calls(t, log); got != "" {
		t.Errorf("the foreground session's handle-lid-switch lock was ignored; invocations %q", got)
	}
}

// A holder in no session is active on every seat (systemd's
// pidref_is_active_session): its lock counts.
func TestHandleLockOutsideSessionsHonoured(t *testing.T) {
	w, log, _ := lidLockWorld(t, 1) // pid 1 leads no session here
	currentVT.Store(1)
	w.handle(evSW, swLID, 1)
	if got := calls(t, log); got != "" {
		t.Errorf("a sessionless holder's handle-lid-switch lock was ignored; invocations %q", got)
	}
}

// A lock whose holder is not known (pid 0) is ignored for the keys, as
// systemd's manager_get_session_by_pidref refuses an unset pid.
func TestHandleLockWithoutPIDIgnored(t *testing.T) {
	w, log, _ := lidLockWorld(t, 0)
	currentVT.Store(1)
	w.handle(evSW, swLID, 1)
	if got := calls(t, log); !strings.Contains(got, "suspend --no-coordination mem") {
		t.Errorf("a holderless handle-lid-switch lock held the lid back; invocations %q", got)
	}
}
