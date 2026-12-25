package main

import (
	"encoding/binary"
	"net"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// A handle this connection already holds pushes its state changes
// unasked, so one can land ahead of the reply to the next command.
// `run --wait` / `run --collect` re-load the transient unit while it
// changes state; reading that event as the reply failed them with
// "unexpected reply: 101".
func TestLoadServiceHandleSkipsPushedEvent(t *testing.T) {
	conn := scripted(t, func(d net.Conn) {
		if _, _, err := control.ReadPacket(d); err != nil {
			return
		}
		sendEvent(d, control.InfoServiceEvent5, 3, control.SvcEventStopped)
		sendEvent(d, control.InfoServiceEvent, 3, control.SvcEventStopped)
		rec := make([]byte, 6)
		binary.LittleEndian.PutUint32(rec[1:5], 9)
		_ = control.WritePacket(d, control.RplyServiceRecord, rec)
	})
	h, err := loadServiceHandle(conn, "x")
	if err != nil || h != 9 {
		t.Fatalf("loadServiceHandle = %d, %v; want 9, nil", h, err)
	}
	// The event is kept for whoever waits on handle 3, not dropped.
	if done, _ := takeStopOutcome(3, "y"); !done {
		t.Errorf("pushed Stopped for handle 3 was dropped: %+v", pendingEvents)
	}
}

// Every other reply read shares the hazard; one sample of the
// multi-packet listings.
func TestListSkipsPushedEvent(t *testing.T) {
	conn := scripted(t, func(d net.Conn) {
		if _, _, err := control.ReadPacket(d); err != nil {
			return
		}
		sendEvent(d, control.InfoServiceEvent5, 3, control.SvcEventStarted)
		_ = control.WritePacket(d, control.RplyListDone, nil)
	})
	if err := cmdList(conn); err != nil {
		t.Fatalf("cmdList = %v", err)
	}
}

// A client that looks at every service (graph) may have one just when it is to
// be unloaded. One refusal was final, and left the unit of a run --collect
// loaded, with its description, for good.
func TestUnloadAsksAgain(t *testing.T) {
	unloads := 0
	conn := scripted(t, func(d net.Conn) {
		for {
			cmd, _, err := control.ReadPacket(d)
			switch {
			case err != nil:
				return
			case cmd == control.CmdQueryDependents:
				_ = control.WritePacket(d, control.RplyDependents, make([]byte, 4))
			case cmd != control.CmdUnloadService:
				rec := make([]byte, 6)
				binary.LittleEndian.PutUint32(rec[1:5], 9)
				_ = control.WritePacket(d, control.RplyServiceRecord, rec)
			default:
				rply := byte(control.RplyNAK)
				if unloads++; unloads == 3 {
					rply = control.RplyACK
				}
				_ = control.WritePacket(d, rply, nil)
			}
		}
	})
	if err := unloadWithin(conn, "run-1", time.Hour); err != nil || unloads != 3 {
		t.Fatalf("%v after %d unloads, want done at the third", err, unloads)
	}
}
