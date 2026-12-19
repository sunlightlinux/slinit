package main

import (
	"net"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

func record(state uint8, handle uint32) []byte {
	b := []byte{state, byte(handle), byte(handle >> 8), byte(handle >> 16), byte(handle >> 24), 0, 0, 0}
	return b
}

// A service event that arrives while the next service is being loaded
// was thrown away with the other unsolicited packets, and two names of
// one service (aliases, one handle) kept only the last name.
func TestLoadServicesKeepsEventsAndAliases(t *testing.T) {
	cli, srv := net.Pipe()
	defer cli.Close()
	defer srv.Close()
	ev := make([]byte, 19)
	ev[0], ev[4] = 7, control.SvcEventStopped
	go func() {
		for i, h := range []uint32{7, 7, 9} {
			if _, _, err := control.ReadPacket(srv); err != nil {
				return
			}
			if i == 1 { // an event for the first service, before the reply
				control.WritePacket(srv, control.InfoServiceEvent5, ev)
			}
			control.WritePacket(srv, control.RplyServiceRecord, record(2, h))
		}
	}()
	handles, queue, err := loadServices(cli, config{names: []string{"a", "a-alias", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(handles[7]) != 2 || handles[7][0] != "a" || handles[7][1] != "a-alias" || len(handles[9]) != 1 {
		t.Errorf("handles = %v, want both names under handle 7", handles)
	}
	if len(queue) != 1 || queue[0].typ != control.InfoServiceEvent5 {
		t.Errorf("queue = %v, want the one event that arrived while loading", queue)
	}
}
