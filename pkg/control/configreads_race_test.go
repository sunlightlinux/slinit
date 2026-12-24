package control

import (
	"path/filepath"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// lock; for the race detector, as TestQueryStringsUnderReload.
func TestConfigReadsUnderReload(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	target := service.NewProcessService(ss, "cr-target")
	ss.AddService(target)
	boot := service.NewInternalService(ss, "boot")
	ss.AddService(boot)
	ss.SetBootServiceName("boot")
	dir := t.TempDir()

	rewrite := func() {
		target.SetLogType(service.LogToFile)
		target.SetLogFileDetails(filepath.Join(dir, "log"), 0o600, -1, -1)
		r := target.Record()
		r.SetExtraCommands(map[string][]string{"act": {"/bin/true"}})
		r.SetExtraStartedCommands(map[string][]string{"sact": {"/bin/true"}})
		r.SetProfiles([]string{"home"})
		r.SetServiceDir(dir)
		boot.Record().SetServiceDir(dir)
		boot.Record().SetWaitsForDirs([]string{"wants.d"})
	}
	rewrite()

	conn := connectTest(t, sockPath)
	defer conn.Close()
	h := findHandle(t, conn, "cr-target")

	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				ss.WithGraphLock(rewrite)
			}
		}
	}()
	for i := 0; i < 20; i++ {
		wantRequest(t, conn, CmdCatLog, EncodeCatLogRequest(h, false), RplyNAK)
		wantRequest(t, conn, CmdListActions, EncodeHandle(h), RplyActionList)
		wantRequest(t, conn, CmdRunAction, append(EncodeHandle(h), EncodeServiceName("none")...), RplyNAK)
		wantRequest(t, conn, CmdQueryServiceLoadDir, EncodeHandle(h), RplyServiceDscDir)
		wantRequest(t, conn, CmdEnableServiceV7, EncodeHandle(h), RplyServiceStatus)
		wantRequest(t, conn, CmdDisableServiceV7, EncodeHandle(h), RplyServiceStatus)
		wantRequest(t, conn, CmdListProfiles, nil, RplyProfileList)
		wantRequest(t, conn, CmdActivateProfile, EncodeServiceName([]string{"home", ""}[i%2]), RplyActivateResult)
	}
	close(stop)
	<-done
}
