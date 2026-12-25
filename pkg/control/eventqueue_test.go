package control

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// subscribeTest finds name over conn, which subscribes conn to it, and
// returns the handle.
func subscribeTest(t *testing.T, conn net.Conn, name string) uint32 {
	t.Helper()
	if err := WritePacket(conn, CmdFindService, EncodeServiceName(name)); err != nil {
		t.Fatal(err)
	}
	rply, body, err := ReadPacket(conn)
	if err != nil || rply != RplyServiceRecord {
		t.Fatalf("find %s: reply %d, %v", name, rply, err)
	}
	return binary.LittleEndian.Uint32(body[1:])
}

// A client that subscribes to a service and then reads nothing does not
// hold up the service manager: an event used to be written with the
// scheduling lock held, and waited writeDeadline for such a client once
// its socket was full. Nothing is lost: when the client reads again it
// gets every event, in order, and then the reply to what it asks next.
func TestStalledSubscriberDoesNotHoldTheManager(t *testing.T) {
	saved := writeDeadline
	writeDeadline = 2 * time.Minute
	server, sockPath := setupTestServer(t)
	defer func() {
		server.Stop()
		writeDeadline = saved
	}()
	ss := server.services
	svc := service.NewInternalService(ss, "busy")
	ss.AddService(svc)
	conn := connectTest(t, sockPath)
	defer conn.Close() // before Stop, which waits for a write in progress
	subscribeTest(t, conn, "busy")

	const rounds = 5000 // over 500 KB of events: more than a socket holds
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range rounds {
			ss.StartService(svc)
			ss.StopService(svc)
		}
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		conn.Close()
		<-done
		t.Fatal("starts and stops waited for a client that does not read")
	}

	if err := WritePacket(conn, CmdQueryVersion, nil); err != nil {
		t.Fatal(err)
	}
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	for i := range 2 * rounds {
		want := service.EventStarted
		if i%2 == 1 {
			want = service.EventStopped
		}
		for _, typ := range []uint8{InfoServiceEvent5, InfoServiceEvent} {
			rply, body, err := ReadPacket(conn)
			if err != nil {
				t.Fatalf("event %d: %v", i, err)
			}
			if rply != typ || service.ServiceEvent(body[4]) != want {
				t.Fatalf("event %d: packet %d, event %d; want %d, %d", i, rply, body[4], typ, want)
			}
		}
	}
	if rply, _, err := ReadPacket(conn); err != nil || rply != RplyCPVersion {
		t.Fatalf("after the events: reply %d, %v; want RplyCPVersion", rply, err)
	}
}

// The events of a service that starts or stops at once come before the
// reply to the command that did it.
func TestEventsPrecedeTheReply(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	ss.AddService(service.NewInternalService(ss, "quick"))
	conn := connectTest(t, sockPath)
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	h := subscribeTest(t, conn, "quick")
	for i := range 200 {
		cmd, want := uint8(CmdStartService), service.EventStarted
		if i%2 == 1 {
			cmd, want = CmdStopService, service.EventStopped
		}
		if err := WritePacket(conn, cmd, append(EncodeHandle(h), 0)); err != nil {
			t.Fatal(err)
		}
		for _, typ := range []uint8{InfoServiceEvent5, InfoServiceEvent, RplyACK} {
			rply, body, err := ReadPacket(conn)
			if err != nil || rply != typ {
				t.Fatalf("round %d: packet %d, %v; want %d", i, rply, err, typ)
			}
			if typ != RplyACK && service.ServiceEvent(body[4]) != want {
				t.Fatalf("round %d: event %d, want %d", i, body[4], want)
			}
		}
	}
}

// A client that lets too much pile up is dropped, and unsubscribed.
func TestSubscriberTooFarBehindIsDropped(t *testing.T) {
	savedMax, savedDeadline := maxQueuedEvents, writeDeadline
	maxQueuedEvents, writeDeadline = 10<<10, 2*time.Minute
	server, sockPath := setupTestServer(t)
	defer func() {
		server.Stop()
		maxQueuedEvents, writeDeadline = savedMax, savedDeadline
	}()
	ss := server.services
	svc := service.NewInternalService(ss, "busy")
	ss.AddService(svc)
	conn := connectTest(t, sockPath)
	defer conn.Close()
	subscribeTest(t, conn, "busy")

	gone := func() bool { return len(server.connList()) == 0 }
	deadline := time.Now().Add(30 * time.Second)
	for !gone() && time.Now().Before(deadline) {
		ss.StartService(svc)
		ss.StopService(svc)
	}
	if !gone() {
		t.Fatal("the connection outlived its event queue")
	}
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Fatalf("the client's stream ended with %v, want EOF", err)
	}
}

// Closing a connection gives the client one writeDeadline for all that
// is queued, not one for each chunk: a client that reads, but slowly,
// held close(), and Server.Stop with it, for as long as it liked. Here
// each chunk takes it about half a writeDeadline, so with a deadline per
// chunk it would be sent all of them.
func TestCloseBoundsASlowReader(t *testing.T) {
	saved := writeDeadline
	writeDeadline = 200 * time.Millisecond
	defer func() { writeDeadline = saved }()

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	c := &Connection{conn: serverConn}

	const part, chunks = writeChunk / 8, 20
	got := make(chan int, 1)
	go func() {
		n, buf := 0, make([]byte, part)
		pace := time.NewTicker(writeDeadline / 16)
		defer pace.Stop()
		for range pace.C {
			m, err := io.ReadFull(clientConn, buf)
			n += m
			if err != nil {
				got <- n
				return
			}
		}
	}()
	c.queueEvent(make([]byte, chunks*writeChunk))
	c.close()
	if n := <-got; n == 0 || n == chunks*writeChunk {
		t.Errorf("the client took %d bytes of %d before the close ended; want a part", n, chunks*writeChunk)
	}
}

// Clients that never read are dropped once too much waits for all of them,
// long before each has let maxQueuedEvents pile up; one that reads stays.
func TestStuckSubscribersShareABound(t *testing.T) {
	savedMax, savedShare, savedDeadline := maxQueuedTotal, queuedShare, writeDeadline
	maxQueuedTotal, queuedShare, writeDeadline = 20<<10, 2<<10, 2*time.Minute
	server, sockPath := setupTestServer(t)
	defer func() {
		server.Stop()
		maxQueuedTotal, queuedShare, writeDeadline = savedMax, savedShare, savedDeadline
	}()
	ss := server.services
	svc := service.NewInternalService(ss, "busy")
	ss.AddService(svc)
	reader := connectTest(t, sockPath)
	defer reader.Close()
	subscribeTest(t, reader, "busy")
	const stuck = 5
	for range stuck {
		conn := connectTest(t, sockPath)
		defer conn.Close()
		subscribeTest(t, conn, "busy")
	}

	most := int64(0)
	deadline := time.Now().Add(30 * time.Second)
	for len(server.connList()) > 1 && time.Now().Before(deadline) {
		ss.StartService(svc)
		ss.StopService(svc)
		most = max(most, server.evQueued.Load())
		for range 4 { // two packets for each of the two
			if _, _, err := ReadPacket(reader); err != nil {
				t.Fatalf("the client that reads was dropped: %v", err)
			}
		}
	}
	if n := len(server.connList()); n != 1 {
		t.Fatalf("%d connections left, want the one that reads", n)
	}
	if limit := maxQueuedTotal + (stuck+1)*int64(queuedShare); most > limit {
		t.Errorf("%d bytes waited at one time, want at most %d", most, limit)
	}
	if n := server.evQueued.Load(); n != 0 {
		t.Errorf("%d bytes still counted with nothing waiting", n)
	}
}
