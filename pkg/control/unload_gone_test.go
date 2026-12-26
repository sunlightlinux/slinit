package control

import (
	"net"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// endClient ends a test's client as the exit of its process does: for
// every copy of the socket. Close alone ends this process's copy, and a
// child that another test's goroutine forked at that moment holds one
// more until its exec, so the server did not see the end in time: on a
// loaded runner the unload below was refused once (round 221 of 300).
func endClient(t *testing.T, conn net.Conn) {
	t.Helper()
	if err := conn.(*net.UnixConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

// A client that has ended holds nothing: "slinitctl stop x; slinitctl
// unload x" was refused now and then, when the server had not yet read the
// end of the first command's connection as the second's request came.
func TestUnloadAfterAnotherClientHasEnded(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	b := connectTest(t, sockPath)
	defer b.Close()

	for i := range 300 {
		x := service.NewInternalService(server.services, "x")
		server.services.AddService(x)
		hb := findHandle(t, b, "x")
		a := connectTest(t, sockPath)
		findHandle(t, a, "x")
		endClient(t, a)
		if err := WritePacket(b, CmdUnloadService, EncodeHandle(hb)); err != nil {
			t.Fatal(err)
		}
		if r, _ := readReply(t, b); r != RplyACK {
			t.Fatalf("round %d: unload after the other client ended: rply=%d, want ACK", i, r)
		}
	}
}

// One that is there, and one whose connection does not end in time, are
// told apart from it: neither is waited for beyond the limit.
func TestWaitForEndedClients(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	x := service.NewInternalService(server.services, "x")
	server.services.AddService(x)
	a := connectTest(t, sockPath)
	defer a.Close()
	findHandle(t, a, "x")

	old := endedClientWait
	endedClientWait = time.Hour
	defer func() { endedClientWait = old }()
	server.waitForEndedClients(nil, x) // a is there: returns at once
	if !server.HeldByClient(x) {
		t.Fatal("a client that is there does not hold x")
	}

	// Its connection cannot end while something is being written to it.
	c := server.connList()[0]
	c.writeMu.Lock()
	endClient(t, a)
	endedClientWait = 20 * time.Millisecond
	server.waitForEndedClients(nil, x)
	if !server.HeldByClient(x) {
		t.Error("the connection has not ended, and yet x is not held")
	}
	c.writeMu.Unlock()
	endedClientWait = time.Hour
	server.waitForEndedClients(nil, x)
	if server.HeldByClient(x) {
		t.Error("waited for the connection's end, and x is still held")
	}
}
