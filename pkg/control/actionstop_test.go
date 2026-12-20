package control

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// Stop waits for the connections, and one that runs an action is in it for
// as long as the action runs: a user's slinit that was told to go down did
// not, after a `slinitctl action` that never ended, its client long gone.
func TestStopEndsARunningAction(t *testing.T) {
	server, sockPath := setupTestServer(t)
	dir := t.TempDir()
	started, hold := filepath.Join(dir, "started"), filepath.Join(dir, "hold")
	svc := service.NewProcessService(server.services, "a")
	svc.Record().SetExtraCommands(map[string][]string{
		// Until the file hold is gone, so that the test can end it too.
		"endless": {"/bin/sh", "-c", `: >"$1"; : >"$0"; while [ -e "$1" ]; do sleep 0.1; done`, started, hold},
	})
	server.services.AddService(svc)
	conn := connectTest(t, sockPath)
	_, p := request(t, conn, CmdLoadService, EncodeServiceName("a"))
	if len(p) < 5 {
		t.Fatal("load: no handle")
	}
	h := binary.LittleEndian.Uint32(p[1:5])
	if err := WritePacket(conn, CmdRunAction, append(EncodeHandle(h), EncodeServiceName("endless")...)); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the action did not start")
		}
	}
	conn.Close() // the client is interrupted

	stopped := make(chan struct{})
	go func() {
		server.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(30 * time.Second):
		t.Error("the server waits for an action that does not end")
		os.Remove(hold)
		<-stopped
	}
}
