package control

import (
	"sync"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// churnServices starts and stops the given services under the queue
// lock, as the event loop and other clients do, until the function it
// returns is called or the test ends. The pause keeps it from outrunning
// a subscribed client until the server gives that one up
// (maxQueuedEvents): these services have no process, and changed state
// two million times a second.
func churnServices(t *testing.T, set *service.ServiceSet, svcs ...service.Service) (stop func()) {
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-quit:
				return
			case <-time.After(20 * time.Microsecond):
			}
			for _, s := range svcs {
				set.StartService(s)
			}
			for i := len(svcs) - 1; i >= 0; i-- {
				set.StopService(svcs[i])
			}
		}
	}()
	stop = sync.OnceFunc(func() { close(quit); <-done })
	t.Cleanup(stop)
	return stop
}

// sendFor repeats send for d.
func sendFor(t *testing.T, d time.Duration, send func() error) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if err := send(); err != nil {
			t.Fatal(err)
		}
	}
}

// A trigger set over the socket can start the service and, through
// Started, its dependents and the queues; it must take the queue lock
// like every other state change. Run under -race: before the fix the
// detector reported SetTrigger against the churning goroutine.
func TestSetTriggerHoldsQueueLock(t *testing.T) {
	server, sock := setupTestServer(t)
	defer server.Stop()
	set := server.services
	trig := service.NewTriggeredService(set, "t")
	set.AddService(trig)
	dept := service.NewInternalService(set, "d")
	set.AddService(dept)
	dept.AddDep(trig, service.DepRegular)
	other := service.NewInternalService(set, "x")
	set.AddService(other)

	conn := connectTest(t, sock)
	defer conn.Close()
	h := findHandle(t, conn, "t")

	stop := churnServices(t, set, dept, other)
	sendFor(t, 500*time.Millisecond, func() error {
		for _, v := range []byte{1, 0} {
			if err := WritePacket(conn, CmdSetTrigger, append(EncodeHandle(h), v)); err != nil {
				return err
			}
			wantReply(t, conn, RplyACK)
		}
		return nil
	})
	stop()
}

// Release, stop --pin, once and reset-failed change service state from
// a connection goroutine; each must do so under the queue lock.
func TestServiceCommandsHoldQueueLock(t *testing.T) {
	server, sock := setupTestServer(t)
	defer server.Stop()
	set := server.services
	a := service.NewInternalService(set, "a")
	set.AddService(a)
	other := service.NewInternalService(set, "x")
	set.AddService(other)

	conn := connectTest(t, sock)
	defer conn.Close()
	h := findHandle(t, conn, "a")

	stop := churnServices(t, set, a, other)
	sendFor(t, 500*time.Millisecond, func() error {
		cmds := []struct {
			cmd     uint8
			payload []byte
		}{
			{CmdReleaseService, EncodeHandle(h)},
			{CmdStopService, append(EncodeHandle(h), 0x01|StopFlagRestarting)},
			{CmdUnpinService, EncodeHandle(h)},
			{CmdOnceService, EncodeHandle(h)},
			{CmdResetFailed, EncodeHandle(h)},
		}
		for _, c := range cmds {
			if err := WritePacket(conn, c.cmd, c.payload); err != nil {
				return err
			}
			wantReply(t, conn, RplyACK, RplyAlreadySS)
		}
		return nil
	})
	stop()
	set.UnpinService(a)
}

// Status, list, boot-time and show replies read fields the state machine
// writes holding the queue lock (start-failed, stop reason, exit status,
// startup times). The handlers encoded them from the connection
// goroutine without it. Run under -race.
func TestStatusRepliesHoldQueueLock(t *testing.T) {
	server, sock := setupTestServer(t)
	defer server.Stop()
	set := server.services
	a := service.NewInternalService(set, "a")
	set.AddService(a)

	conn := connectTest(t, sock)
	defer conn.Close()
	h := findHandle(t, conn, "a")

	stop := churnServices(t, set, a)
	sendFor(t, 500*time.Millisecond, func() error {
		for _, cmd := range []uint8{CmdServiceStatus, CmdServiceStatus5, CmdServiceStatus6, CmdServiceShow} {
			if err := WritePacket(conn, cmd, EncodeHandle(h)); err != nil {
				return err
			}
			wantReply(t, conn, RplyServiceStatus, RplyServiceShow)
		}
		if err := WritePacket(conn, CmdBootTime, nil); err != nil {
			return err
		}
		wantReply(t, conn, RplyBootTime)
		for _, cmd := range []uint8{CmdListServices, CmdListServices5} {
			if err := WritePacket(conn, cmd, nil); err != nil {
				return err
			}
			for {
				if rply, _ := readReply(t, conn); rply == RplyListDone {
					break
				}
			}
		}
		return nil
	})
	stop()
}
