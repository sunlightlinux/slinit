package control

import (
	"encoding/binary"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/service"
)

// slowLoader has the service late, whose scripts take until run is closed.
type slowLoader struct {
	service.ServiceLoader
	begun, run chan struct{}
}

func (l *slowLoader) LoadRunsScripts(name string) bool { return name == "late" }
func (l *slowLoader) PrepareLoad(string, bool)         { close(l.begun); <-l.run }

// A stop that drops the start chain-to has asked for is one on request: a
// container that ends for it has not failed.
func TestStopOfWaitingTriggerMarks(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	set := server.services
	l := &slowLoader{ServiceLoader: set.GetLoader(), begun: make(chan struct{}), run: make(chan struct{})}
	set.SetLoader(l)
	origin := service.NewInternalService(set, "origin")
	origin.Record().SetChainTo("late")
	origin.Record().Flags.AlwaysChain = true
	set.AddService(origin)
	set.StartService(origin)
	set.StopService(origin)
	select {
	case <-l.begun:
	case <-time.After(20 * time.Second):
		t.Fatal("the scripts are not run")
	}
	late := service.NewInternalService(set, "late")
	set.AddService(late)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	if err := WritePacket(conn, CmdFindService, EncodeServiceName("late")); err != nil {
		t.Fatal(err)
	}
	_, payload := readReply(t, conn)
	h := binary.LittleEndian.Uint32(payload[1:5])
	if set.OperatorStopRequested() {
		t.Fatal("marked before the stop")
	}
	if err := WritePacket(conn, CmdStopService, append(EncodeHandle(h), 0)); err != nil {
		t.Fatal(err)
	}
	wantReply(t, conn, RplyAlreadySS)
	if !set.OperatorStopRequested() {
		t.Error("the stop that drops the start does not count as one on request")
	}
	close(l.run)
	for end := time.Now().Add(20 * time.Second); set.CountActiveServices() != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d active", set.CountActiveServices())
		}
	}
	if late.State() != service.StateStopped {
		t.Errorf("late is %v", late.State())
	}
}
