package control

import (
	"fmt"
	"testing"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// A connection's handle maps are written by its own goroutine
// (allocHandle / handleCloseHandle) and read by whichever goroutine
// drives the state machine (ServiceEvent -> findHandle): a process
// exit, a timer, another connection. Unlocked, that is Go's
// unrecoverable "concurrent map read and map write" — in PID 1, a
// kernel panic. slinit-monitor with two names, add-dep and enable all
// take a second handle while the first service may be changing state.
func TestHandleMapsSafeAgainstServiceEvents(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	flip := service.NewInternalService(server.services, "flip")
	server.services.AddService(flip)
	for i := 0; i < 64; i++ {
		server.services.AddService(service.NewInternalService(server.services, fmt.Sprintf("s%d", i)))
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()
	// Drain events in background so writes never block.
	findHandle(t, conn, "flip") // subscribe to flip's events

	// State machine side: flip generates events, a few for each request.
	// Without a limit it outran this client, which reads a packet at a
	// time, until the server gave the client up (maxQueuedEvents).
	flips, done := make(chan struct{}, 8), make(chan struct{})
	go func() {
		defer close(done)
		for range flips {
			server.services.StartService(flip)
			server.services.StopService(flip)
		}
	}()

	defer func() { close(flips); <-done }() // also when it fails: the tests after it share the journal
	request := func(cmd uint8, payload []byte) []byte {
		select {
		case flips <- struct{}{}:
		default:
		}
		WritePacket(conn, cmd, payload)
		_, p := readReply(t, conn)
		return p
	}

	for round := 0; round < 200; round++ {
		var hs []uint32
		for i := 0; i < 64; i++ {
			p := request(CmdFindService, EncodeServiceName(fmt.Sprintf("s%d", i)))
			h, _ := DecodeHandle(p[1:])
			hs = append(hs, h)
		}
		for _, h := range hs {
			request(CmdCloseHandle, EncodeHandle(h))
		}
	}
}
