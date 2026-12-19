package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// sendEvent writes an event packet. A real encoder needs a live service;
// the wait reads only the handle and event bytes.
func sendEvent(conn net.Conn, kind uint8, handle uint32, event uint8) {
	payload := make([]byte, 64)
	payload[0], payload[1], payload[2], payload[3] = byte(handle), byte(handle>>8), byte(handle>>16), byte(handle>>24)
	payload[4] = event
	// The client may be done before the daemon end has finished writing;
	// the write then fails on the closed pipe, which is not a failure here.
	_ = control.WritePacket(conn, kind, payload)
}

// scripted runs fn on the daemon end of a pipe, as the daemon writes.
func scripted(t *testing.T, fn func(daemon net.Conn)) net.Conn {
	t.Helper()
	pendingEvents = nil
	t.Cleanup(func() { pendingEvents = nil })
	client, daemon := net.Pipe()
	t.Cleanup(func() { client.Close(); daemon.Close() })
	go func() { fn(daemon) }()
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	return client
}

// A stop waits for Stopped, past what comes on the way there.
func TestAwaitStopWaitsForStopped(t *testing.T) {
	const h = 7
	conn := scripted(t, func(d net.Conn) {
		sendEvent(d, control.InfoServiceEvent5, h, control.SvcEventStartCancelled)
		sendEvent(d, control.InfoServiceEvent, h, control.SvcEventStartCancelled)
		sendEvent(d, control.InfoServiceEvent5, h+1, control.SvcEventStopped) // another service
		sendEvent(d, control.InfoServiceEvent, h+1, control.SvcEventStopped)
		sendEvent(d, control.InfoServiceEvent5, h, control.SvcEventStopped)
		sendEvent(d, control.InfoServiceEvent, h, control.SvcEventStopped)
	})
	if err := awaitStopOutcome(conn, h, "x"); err != nil {
		t.Errorf("awaitStopOutcome = %v", err)
	}
}

// A start issued during the stop cancels it, and that is reported.
func TestAwaitStopReportsCancel(t *testing.T) {
	conn := scripted(t, func(d net.Conn) {
		sendEvent(d, control.InfoServiceEvent5, 1, control.SvcEventStopCancelled)
		sendEvent(d, control.InfoServiceEvent, 1, control.SvcEventStopCancelled)
	})
	if err := awaitStopOutcome(conn, 1, "x"); err == nil || !strings.Contains(err.Error(), "cancelled") {
		t.Errorf("awaitStopOutcome = %v, want a cancelled error", err)
	}
}

// The daemon going away mid-stop is an error, not a claimed stop.
func TestAwaitStopDaemonGone(t *testing.T) {
	conn := scripted(t, func(d net.Conn) { d.Close() })
	if err := awaitStopOutcome(conn, 1, "x"); err == nil || !strings.Contains(err.Error(), "waiting for") {
		t.Errorf("awaitStopOutcome = %v", err)
	}
}

// The v4 half of a transition can still be unread when v5 arrived before
// the command's reply: the wait must read it, not return on v5, or restart
// would take it for the outcome of the start that follows.
func TestAwaitStopConsumesTheWholePair(t *testing.T) {
	conn := scripted(t, func(d net.Conn) {
		sendEvent(d, control.InfoServiceEvent, 1, control.SvcEventStopped)
		sendEvent(d, control.InfoServiceEvent5, 1, control.SvcEventStarted)
		sendEvent(d, control.InfoServiceEvent, 1, control.SvcEventStarted)
	})
	pendingEvents = []pendingEvent{{handle: 1, event: control.SvcEventStopped}} // v5 stashed
	if err := awaitStopOutcome(conn, 1, "x"); err != nil {
		t.Fatalf("awaitStopOutcome = %v", err)
	}
	pendingEvents = nil
	if err := awaitStartOutcome(conn, 1, "x"); err != nil {
		t.Errorf("the start after the stop saw a stale event: %v", err)
	}
}

// Starting a stopping service begins with StopCancelled, which is not how
// the start ends.
func TestAwaitStartIgnoresStopCancelled(t *testing.T) {
	conn := scripted(t, func(d net.Conn) {
		sendEvent(d, control.InfoServiceEvent, 1, control.SvcEventStopCancelled)
		sendEvent(d, control.InfoServiceEvent, 1, control.SvcEventFailedStart)
	})
	if err := awaitStartOutcome(conn, 1, "x"); err == nil || !strings.Contains(err.Error(), "failed to start") {
		t.Errorf("awaitStartOutcome = %v, want failed to start", err)
	}
}

// A start asked for while the service stops begins when that stop is over:
// the Stopped in between, sent with STARTED as the target, is not how the
// start ends. One sent for a service that stays down is.
func TestAwaitStartPassesTheStopItWaitedFor(t *testing.T) {
	stopped := func(d net.Conn, target service.ServiceState) {
		p := make([]byte, 64)
		p[0], p[4], p[6] = 1, control.SvcEventStopped, byte(target)
		_ = control.WritePacket(d, control.InfoServiceEvent5, p)
		_ = control.WritePacket(d, control.InfoServiceEvent, p)
	}
	conn := scripted(t, func(d net.Conn) {
		stopped(d, service.StateStarted)
		sendEvent(d, control.InfoServiceEvent, 1, control.SvcEventStarted)
	})
	if err := awaitStartOutcome(conn, 1, "x"); err != nil {
		t.Errorf("a start after the stop under way: %v, want started", err)
	}
	conn = scripted(t, func(d net.Conn) { stopped(d, service.StateStopped) })
	if err := awaitStartOutcome(conn, 1, "x"); err == nil || !strings.Contains(err.Error(), "stopped instead") {
		t.Errorf("a start that ended in a stop: %v, want an error", err)
	}
}

func TestAwaitEnabled(t *testing.T) {
	const h = 7
	silent := func(net.Conn) {}
	for _, c := range []struct {
		name    string
		status  []byte
		noWait  bool
		daemon  func(net.Conn)
		wantErr string
	}{
		{"already started: nothing to wait for", []byte{statusStarted, statusStarted}, false, silent, ""},
		{"failed in the reply", []byte{statusStopped, statusStopped, control.StatusFlagStartFailed}, false, silent, "failed to start"},
		{"not started: the source is down", []byte{statusStopped, statusStopped, 0}, false, silent, ""},
		{"no-wait", []byte{1, statusStarted}, true, silent, ""},
		{"starting, then started", []byte{1, statusStarted}, false, func(d net.Conn) {
			sendEvent(d, control.InfoServiceEvent5, h, control.SvcEventStarted)
			sendEvent(d, control.InfoServiceEvent, h, control.SvcEventStarted)
		}, ""},
		{"starting, then failed", []byte{1, statusStarted}, false, func(d net.Conn) {
			sendEvent(d, control.InfoServiceEvent5, h, control.SvcEventFailedStart)
			sendEvent(d, control.InfoServiceEvent, h, control.SvcEventFailedStart)
		}, "failed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := scripted(t, c.daemon)
			err := awaitEnabled(conn, h, "x", c.status, c.noWait)
			if c.wantErr == "" && err != nil {
				t.Errorf("err = %v", err)
			}
			if c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
				t.Errorf("err = %v, want %q", err, c.wantErr)
			}
		})
	}
}

func TestAwaitDisabled(t *testing.T) {
	const h = 7
	silent := func(net.Conn) {}
	stopped := func(d net.Conn) {
		sendEvent(d, control.InfoServiceEvent5, h, control.SvcEventStopped)
		sendEvent(d, control.InfoServiceEvent, h, control.SvcEventStopped)
	}
	for _, c := range []struct {
		name   string
		status []byte
		noWait bool
		daemon func(net.Conn)
	}{
		{"already stopped: nothing to wait for", []byte{statusStopped, statusStopped}, false, silent},
		{"stopping, then stopped", []byte{statusStopping, statusStopped}, false, stopped},
		// These two would hang here if they waited, as no event comes.
		{"required by something else", []byte{statusStarted, statusStarted}, false, silent},
		{"restarting", []byte{statusStopping, statusStarted}, false, silent},
		{"no-wait", []byte{statusStopping, statusStopped}, true, silent},
		{"old daemon, no status", nil, false, silent},
	} {
		t.Run(c.name, func(t *testing.T) {
			conn := scripted(t, c.daemon)
			if err := awaitDisabled(conn, h, "x", c.status, c.noWait); err != nil {
				t.Errorf("err = %v", err)
			}
		})
	}
}

// The directory the source declares, as enable used; a link left elsewhere dangles.
func TestCompatLinkPath(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("boot", "type = internal\nwaits-for.d: boot.d\n")
	write("plain", "type = internal\n")
	if got, want := compatLinkPath(dir, "boot", "x"), filepath.Join(dir, "boot.d", "x"); got != want {
		t.Errorf("declared: %q, want %q", got, want)
	}
	if got, want := compatLinkPath(dir, "plain", "x"), filepath.Join(dir, "waits-for.d", "x"); got != want {
		t.Errorf("none declared: %q, want %q", got, want)
	}
}
