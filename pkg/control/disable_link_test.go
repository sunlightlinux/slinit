package control

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// it comes back at the next boot, so the client must be told.
func TestDisableReportsLinkNotRemoved(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	boot, child := service.NewInternalService(ss, "boot"), service.NewInternalService(ss, "child")
	ss.AddService(boot)
	ss.AddService(child)
	ss.SetBootServiceName("boot")
	dir := t.TempDir()
	boot.Record().SetServiceDir(dir)
	boot.Record().AddDep(child, service.DepWaitsFor)
	// A directory that is not empty in the link's place: no user, root
	// included, can remove it with unlink or rmdir.
	if err := os.MkdirAll(filepath.Join(dir, "waits-for.d", "child", "x"), 0o755); err != nil {
		t.Fatal(err)
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()
	h := EncodeHandle(findHandle(t, conn, "child"))
	for _, cmd := range []uint8{CmdDisableServiceV7, CmdDisableService} {
		rply, p := request(t, conn, cmd, h)
		if rply != RplyNAK || !strings.Contains(string(p), "waits-for.d") {
			t.Errorf("command %d: reply %d %q, want NAK with the reason", cmd, rply, p)
		}
	}
	if n := len(boot.Record().Dependencies()); n != 0 {
		t.Errorf("%d dependencies left, want the runtime one removed", n)
	}
}
