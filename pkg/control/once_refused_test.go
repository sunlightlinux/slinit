package control

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// start, and started one that refuses a manual start.
func TestOnceIsRefusedWhereStartIs(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	add := func(name string) service.Service {
		s := service.NewInternalService(ss, name)
		ss.AddService(s)
		return s
	}
	pinned, refusing, plain := add("pinned"), add("refusing"), add("plain")
	ss.PinStopService(pinned)
	refusing.Record().SetRefuseManualStart(true)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	for _, c := range []struct {
		svc  service.Service
		want uint8
		st   service.ServiceState
	}{
		{pinned, RplyPinnedStopped, service.StateStopped},
		{refusing, RplyManualRefused, service.StateStopped},
		{plain, RplyACK, service.StateStarted},
	} {
		h := EncodeHandle(findHandle(t, conn, c.svc.Name()))
		if rply, _ := request(t, conn, CmdOnceService, h); rply != c.want {
			t.Errorf("once %s: reply %d, want %d", c.svc.Name(), rply, c.want)
		}
		if got := c.svc.State(); got != c.st {
			t.Errorf("once %s: state %v, want %v", c.svc.Name(), got, c.st)
		}
	}
}
