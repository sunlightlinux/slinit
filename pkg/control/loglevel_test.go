package control

import (
	"testing"

	"github.com/sunlightlinux/slinit/pkg/logging"
)

// slinitctl log-level reads and sets the running daemon's level; a bad op
// or level is refused and leaves the level alone.
func TestLogLevelQueryAndSet(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	conn := connectTest(t, sockPath)
	defer conn.Close()

	ask := func(payload []byte) (uint8, []byte) {
		t.Helper()
		if err := WritePacket(conn, CmdLogLevel, payload); err != nil {
			t.Fatal(err)
		}
		return readReply(t, conn)
	}

	rply, p := ask([]byte{LogLevelQuery})
	if rply != RplyLogLevel || len(p) != 2 || logging.Level(p[0]) != logging.LevelError {
		t.Fatalf("query: reply %d %v, want RplyLogLevel [error error]", rply, p)
	}
	rply, p = ask([]byte{LogLevelSet, byte(logging.LevelDebug)})
	if rply != RplyLogLevel || logging.Level(p[0]) != logging.LevelDebug || logging.Level(p[1]) != logging.LevelDebug {
		t.Fatalf("set debug: reply %d %v", rply, p)
	}
	if got := server.logger.Level(); got != logging.LevelDebug {
		t.Fatalf("logger level %v after set, want debug", got)
	}
	for _, bad := range [][]byte{nil, {9}, {LogLevelSet}, {LogLevelSet, 200}} {
		if rply, _ := ask(bad); rply != RplyBadReq {
			t.Errorf("payload %v: reply %d, want RplyBadReq", bad, rply)
		}
	}
	if got := server.logger.Level(); got != logging.LevelDebug {
		t.Errorf("a refused request changed the level to %v", got)
	}
}
