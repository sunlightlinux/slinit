package control

import (
	"strings"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A reply larger than a packet is refused with the reason, and the
// connection goes on.
func TestReplyTooLargeKeepsTheConnection(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	svc := service.NewInternalService(server.services, "big-env")
	server.services.AddService(svc)
	conn := connectTest(t, sockPath)
	defer conn.Close()
	handle := findHandle(t, conn, "big-env")

	for _, key := range []string{"A", "B"} {
		if err := WritePacket(conn, CmdSetEnv, EncodeSetEnv(handle, key, strings.Repeat("x", 40000), false)); err != nil {
			t.Fatal(err)
		}
		if rply, _ := readReply(t, conn); rply != RplyACK {
			t.Fatalf("setenv %s: reply %d", key, rply)
		}
	}
	if err := WritePacket(conn, CmdGetAllEnv, EncodeHandle(handle)); err != nil {
		t.Fatal(err)
	}
	if rply, payload := readReply(t, conn); rply != RplyNAK || !strings.Contains(string(payload), "larger than") {
		t.Fatalf("getallenv: reply %d %q, want a refusal that says why", rply, payload)
	}
	if err := WritePacket(conn, CmdGetAllEnv, EncodeHandle(0)); err != nil {
		t.Fatal(err)
	}
	if rply, _ := readReply(t, conn); rply != RplyEnvList {
		t.Fatalf("the next request: reply %d, want its answer", rply)
	}
}
