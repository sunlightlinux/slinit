package control

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A shutdown scheduled while the machine was going down was accepted, and
// its nologin file outlived a soft reboot: the system that came up refused
// every login, with nobody left who knew the file to be slinit's.
func TestNoScheduleOnceGoingDown(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	server.NologinPath = filepath.Join(t.TempDir(), "nologin")
	var refuse error
	server.ScheduleRefused = func() error { return refuse }
	soon, err := EncodeScheduleShutdown(service.ShutdownSoftReboot, time.Minute, "")
	if err != nil {
		t.Fatal(err)
	}
	ask := func(when string, want uint8, file bool) {
		t.Helper()
		conn := connectTest(t, sockPath)
		defer conn.Close()
		rply, why := request(t, conn, CmdScheduleShutdown, soon)
		if rply != want || (want == RplyNAK && !strings.Contains(string(why), "under way")) {
			t.Errorf("%s: reply %d %q, want %d", when, rply, why, want)
		}
		if _, err := os.Stat(server.NologinPath); (err == nil) != file {
			t.Errorf("%s: nologin file there: %v, want %v", when, err == nil, file)
		}
	}
	refuse = errors.New("a shutdown (softreboot) is under way")
	ask("during a shutdown", RplyNAK, false)
	refuse = nil
	ask("before one", RplyACK, true)
	server.CloseSchedule() // one that another shutdown overtook
	if _, err := os.Stat(server.NologinPath); err == nil {
		t.Error("the nologin file is left for the next image")
	}
	ask("after the schedule was closed", RplyNAK, false)
	if _, _, ok := server.ScheduledShutdownInfo(); ok {
		t.Error("a shutdown is still scheduled")
	}
}
