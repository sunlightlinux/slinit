package main

import (
	"encoding/binary"
	"net"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/control"
)

// A refused unload was always put down to a dependent, also where another
// client was the reason.
func TestUnloadRefusedNamesTheReason(t *testing.T) {
	for _, c := range []struct {
		dependents uint32
		want       string
	}{
		{0, "another client, such as slinit-monitor, is using it"},
		{1, "dependency of another service, or another client"},
	} {
		conn := scripted(t, func(d net.Conn) {
			for {
				cmd, _, err := control.ReadPacket(d)
				if err != nil {
					return
				}
				switch cmd {
				case control.CmdUnloadService:
					err = control.WritePacket(d, control.RplyNAK, nil)
				case control.CmdQueryDependents:
					p := binary.LittleEndian.AppendUint32(nil, c.dependents)
					for i := range c.dependents {
						p = binary.LittleEndian.AppendUint32(p, 9+i)
					}
					err = control.WritePacket(d, control.RplyDependents, p)
				default: // find or load: state, handle, target state
					err = control.WritePacket(d, control.RplyServiceRecord, []byte{0, 7, 0, 0, 0, 0})
				}
				if err != nil {
					return
				}
			}
		})
		if err := unloadWithin(conn, "x", 0); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%d dependents: %v, want %q", c.dependents, err, c.want)
		}
	}
}
