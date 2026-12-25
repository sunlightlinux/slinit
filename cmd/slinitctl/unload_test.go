package main

import (
	"encoding/binary"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/service"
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
				case control.CmdQueryDependencies:
					err = control.WritePacket(d, control.RplyDependencies, []byte{1, 0, 0, 0, 7, 0, 0, 0, byte(service.DepWaitsFor)})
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

// The daemon lists a service that is only ordered after or before this one as
// a dependent too, but it is not what an unload is refused for.
func TestUnloadAsksAgainDespiteOrdering(t *testing.T) {
	for _, c := range []struct {
		edge    service.DependencyType
		unloads int
	}{
		{service.DepAfter, 3},
		{service.DepBefore, 3},
		{service.DepWaitsFor, 1},
		{service.DepRegular, 1},
	} {
		unloads := 0
		conn := scripted(t, func(d net.Conn) {
			for {
				cmd, _, err := control.ReadPacket(d)
				if err != nil {
					return
				}
				switch cmd {
				case control.CmdUnloadService:
					rply := byte(control.RplyNAK)
					if unloads++; unloads == 3 {
						rply = control.RplyACK
					}
					err = control.WritePacket(d, rply, nil)
				case control.CmdQueryDependents:
					err = control.WritePacket(d, control.RplyDependents, []byte{1, 0, 0, 0, 9, 0, 0, 0})
				case control.CmdQueryDependencies: // of 9: two services
					err = control.WritePacket(d, control.RplyDependencies, []byte{2, 0, 0, 0,
						5, 0, 0, 0, byte(service.DepRegular), 7, 0, 0, 0, byte(c.edge)})
				default:
					err = control.WritePacket(d, control.RplyServiceRecord, []byte{0, 7, 0, 0, 0, 0})
				}
				if err != nil {
					return
				}
			}
		})
		if err := unloadWithin(conn, "x", time.Hour); (err == nil) != (c.unloads == 3) || unloads != c.unloads {
			t.Errorf("%v: %v after %d unloads, want %d", c.edge, err, unloads, c.unloads)
		}
	}
}
