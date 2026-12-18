package control

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// it started was in nothing the shutdown stops.
func TestActivateProfileRefusedDuringShutdown(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	s := service.NewInternalService(ss, "p-home")
	s.Record().SetProfiles([]string{"home"})
	ss.AddService(s)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	ss.StopAllServices(service.ShutdownPoweroff)

	rply, _ := request(t, conn, CmdActivateProfile, EncodeServiceName("home"))
	if rply != RplyShuttingDown {
		t.Errorf("reply %d, want RplyShuttingDown", rply)
	}
	if st := s.State(); st != service.StateStopped {
		t.Errorf("service is %v after the shutdown began, want STOPPED", st)
	}
	if p := ss.ActiveProfile(); p != "" {
		t.Errorf("active profile %q, want none", p)
	}
}
