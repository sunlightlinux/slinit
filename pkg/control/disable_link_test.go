package control

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sunlightlinux/slinit/internal/statefile"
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

// A "from" handle that names no service is refused. The request was carried
// out on the boot service instead.
func TestEnableDisableRefuseABadFromHandle(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	boot := service.NewInternalService(ss, "boot")
	enabled, other := service.NewInternalService(ss, "enabled"), service.NewInternalService(ss, "other")
	for _, s := range []service.Service{boot, enabled, other} {
		ss.AddService(s)
	}
	ss.SetBootServiceName("boot")
	boot.Record().AddDep(enabled, service.DepWaitsFor)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	for _, c := range []struct {
		cmd uint8
		svc string
	}{
		{CmdEnableService, "other"}, {CmdEnableServiceV7, "other"},
		{CmdDisableService, "enabled"}, {CmdDisableServiceV7, "enabled"},
	} {
		h := EncodeHandle(findHandle(t, conn, c.svc))
		for _, from := range [][]byte{{0xff, 0xff, 0xff, 0x7f}, {1, 0}} {
			if rply, _ := request(t, conn, c.cmd, append(h[:4:4], from...)); rply != RplyBadReq {
				t.Errorf("command %d, from %v: reply %d, want BADREQ", c.cmd, from, rply)
			}
			ss.WithGraphLock(func() {
				if deps := boot.Record().Dependencies(); len(deps) != 1 || deps[0].To != enabled {
					t.Errorf("command %d, from %v: the boot service's dependencies changed", c.cmd, from)
				}
			})
		}
	}
}

// The link an enable makes, and its removal, are on the disk when the client
// is answered: a power cut soon after undid either.
func TestEnableDisableSyncTheLinksDirectory(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	boot, child := service.NewInternalService(ss, "boot"), service.NewInternalService(ss, "child")
	ss.AddService(boot)
	ss.AddService(child)
	ss.SetBootServiceName("boot")
	dir := t.TempDir()
	boot.Record().SetServiceDir(dir)
	links := filepath.Join(dir, "waits-for.d")

	var mu sync.Mutex
	var synced []string
	defer statefile.SetSyncHook(func(f *os.File) error {
		_, err := os.Lstat(filepath.Join(links, "child"))
		mu.Lock()
		defer mu.Unlock()
		synced = append(synced, fmt.Sprintf("%s link=%v", f.Name(), err == nil))
		return nil
	})()
	conn := connectTest(t, sockPath)
	defer conn.Close()
	h := EncodeHandle(findHandle(t, conn, "child"))
	for i, c := range []struct {
		cmd  uint8
		want []string
	}{
		{CmdEnableService, []string{links + " link=true", dir + " link=true"}},
		{CmdEnableService, nil}, // there already
		{CmdDisableService, []string{links + " link=false"}},
		{CmdDisableService, nil},
		{CmdEnableServiceV7, []string{links + " link=true"}},
	} {
		if rply, p := request(t, conn, c.cmd, h); rply != RplyACK && rply != RplyServiceStatus {
			t.Fatalf("request %d: reply %d %q", i, rply, p)
		}
		mu.Lock()
		if !slices.Equal(synced, c.want) {
			t.Errorf("request %d: synced %q, want %q", i, synced, c.want)
		}
		synced = nil
		mu.Unlock()
	}
}
