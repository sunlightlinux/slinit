package control

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// testLogger implements service.ServiceLogger for tests.
type testLogger struct{}

func (l *testLogger) ServiceStarted(name string)               {}
func (l *testLogger) ServiceStopped(name string)               {}
func (l *testLogger) ServiceFailed(name string, dep bool)      {}
func (l *testLogger) Error(format string, args ...interface{}) {}
func (l *testLogger) Info(format string, args ...interface{})  {}

func setupTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "test.socket")

	ss := service.NewServiceSet(&testLogger{})
	logger := logging.New(logging.LevelError)
	server := NewServer(ss, sockPath, logger)

	ctx := context.Background()
	if err := server.Start(ctx); err != nil {
		t.Fatalf("Failed to start server: %v", err)
	}

	return server, sockPath
}

func connectTest(t *testing.T, sockPath string) net.Conn {
	t.Helper()
	// Wait briefly for server to be ready
	var conn net.Conn
	var err error
	for i := 0; i < 10; i++ {
		conn, err = net.Dial("unix", sockPath)
		if err == nil {
			return conn
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("Failed to connect: %v", err)
	return nil
}

// readReply reads packets from conn, skipping any unsolicited info packets
// (InfoServiceEvent, InfoEnvEvent), and returns the first reply packet.
func readReply(t *testing.T, conn net.Conn) (uint8, []byte) {
	t.Helper()
	for {
		rply, payload, err := ReadPacket(conn)
		if err != nil {
			t.Fatalf("Read error: %v", err)
		}
		// Skip unsolicited info packets. Matched by code, not by
		// `>= 100`: reply codes pass 100 too (RplyJournalEntry is 115,
		// RplyStartAllResult 119), and the blanket comparison silently
		// swallowed them, so a test waiting for such a reply hung until
		// the deadline. The daemon-side client filters by code for the
		// same reason.
		if rply == InfoServiceEvent || rply == InfoServiceEvent5 || rply == InfoEnvEvent {
			continue
		}
		return rply, payload
	}
}

// wantReply reads a reply whose contents the test does not need, and fails
// when it is none of codes: a refused request tests something else.
func wantReply(t *testing.T, conn net.Conn, codes ...uint8) {
	t.Helper()
	if rply, _ := readReply(t, conn); !slices.Contains(codes, rply) {
		t.Fatalf("reply %d, want one of %v", rply, codes)
	}
}

func TestQueryVersion(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Send query version
	if err := WritePacket(conn, CmdQueryVersion, nil); err != nil {
		t.Fatalf("Write error: %v", err)
	}

	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}

	if rply != RplyCPVersion {
		t.Fatalf("Expected CPVersion reply, got %d", rply)
	}
	if len(payload) < 4 {
		t.Fatalf("Payload too short: expected 4 bytes, got %d", len(payload))
	}
	minCompat := binary.LittleEndian.Uint16(payload[0:])
	actualVer := binary.LittleEndian.Uint16(payload[2:])
	if minCompat != MinCompatVersion {
		t.Fatalf("Expected min_compat %d, got %d", MinCompatVersion, minCompat)
	}
	if actualVer != CPVersion {
		t.Fatalf("Expected version %d, got %d", CPVersion, actualVer)
	}
	// Verify bidirectional compat: our version >= server's min compat
	if CPVersion < minCompat {
		t.Fatal("Client version is below server's min compat")
	}
}

func TestFindServiceMissing(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	conn := connectTest(t, sockPath)
	defer conn.Close()

	nameData := EncodeServiceName("nonexistent")
	if err := WritePacket(conn, CmdFindService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}

	rply, _, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}

	if rply != RplyNoService {
		t.Fatalf("Expected NoService reply, got %d", rply)
	}
}

func TestFindServiceExists(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	// Add a test service
	svc := service.NewInternalService(server.services, "test-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	nameData := EncodeServiceName("test-svc")
	if err := WritePacket(conn, CmdFindService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}

	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}

	if rply != RplyServiceRecord {
		t.Fatalf("Expected ServiceRecord reply, got %d", rply)
	}
	if len(payload) < 6 {
		t.Fatal("Payload too short")
	}

	state := payload[0]
	if service.ServiceState(state) != service.StateStopped {
		t.Fatalf("Expected STOPPED state, got %d", state)
	}
}

func TestStartStopService(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "test-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Load service to get handle
	nameData := EncodeServiceName("test-svc")
	if err := WritePacket(conn, CmdLoadService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("Expected ServiceRecord, got %d", rply)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Start the service
	if err := WritePacket(conn, CmdStartService, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("Expected ACK, got %d", rply)
	}

	// Verify state
	if svc.State() != service.StateStarted {
		t.Fatalf("Expected STARTED, got %s", svc.State())
	}

	// Start again - should get AlreadySS
	if err := WritePacket(conn, CmdStartService, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyAlreadySS {
		t.Fatalf("Expected AlreadySS, got %d", rply)
	}

	// Stop the service
	if err := WritePacket(conn, CmdStopService, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("Expected ACK, got %d", rply)
	}

	if svc.State() != service.StateStopped {
		t.Fatalf("Expected STOPPED, got %s", svc.State())
	}
}

func TestWakeService(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	// parent waits-for child (soft dep — parent stays active if child stops)
	parent := service.NewInternalService(server.services, "parent")
	child := service.NewInternalService(server.services, "child")
	server.services.AddService(parent)
	server.services.AddService(child)
	parent.Record().AddDep(child, service.DepWaitsFor)

	// Start parent (child starts too)
	server.services.StartService(parent)
	if child.State() != service.StateStarted {
		t.Fatalf("child expected STARTED, got %s", child.State())
	}

	// Stop child — parent stays STARTED (soft dep)
	child.Stop(true)
	server.services.ProcessQueues()

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Load child handle
	nameData := EncodeServiceName("child")
	if err := WritePacket(conn, CmdLoadService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("Expected ServiceRecord, got %d", rply)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Wake child — parent is still active
	if err := WritePacket(conn, CmdWakeService, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("Expected ACK, got %d", rply)
	}

	if child.State() != service.StateStarted {
		t.Fatalf("child expected STARTED after wake, got %s", child.State())
	}
	if child.Record().IsMarkedActive() {
		t.Fatal("child should NOT be marked active after wake")
	}
}

func TestWakeServiceNoDependents(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "lonely")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	nameData := EncodeServiceName("lonely")
	if err := WritePacket(conn, CmdLoadService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Wake with no dependents — should get NAK
	if err := WritePacket(conn, CmdWakeService, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyNAK {
		t.Fatalf("Expected NAK for no dependents, got %d", rply)
	}
}

func TestReleaseServiceStops(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	// Start a service explicitly (marked active, no dependents)
	svc := service.NewInternalService(server.services, "release-svc")
	server.services.AddService(svc)
	server.services.StartService(svc)

	if svc.State() != service.StateStarted {
		t.Fatalf("Expected STARTED, got %s", svc.State())
	}
	if !svc.Record().IsMarkedActive() {
		t.Fatal("Expected marked active after start")
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()

	nameData := EncodeServiceName("release-svc")
	if err := WritePacket(conn, CmdLoadService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Release — no other dependents, so service should stop
	if err := WritePacket(conn, CmdReleaseService, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("Expected ACK, got %d", rply)
	}

	if svc.Record().IsMarkedActive() {
		t.Error("Expected not marked active after release")
	}
	if svc.State() != service.StateStopped {
		t.Errorf("Expected STOPPED (no dependents), got %s", svc.State())
	}
}

func TestReleaseServiceStaysRunning(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	// parent depends-on child (hard dep)
	parent := service.NewInternalService(server.services, "parent")
	child := service.NewInternalService(server.services, "child")
	server.services.AddService(parent)
	server.services.AddService(child)
	parent.Record().AddDep(child, service.DepRegular)

	// Start parent → child starts as dependency
	server.services.StartService(parent)

	// Also explicitly start child (mark it active)
	server.services.StartService(child)

	if !child.Record().IsMarkedActive() {
		t.Fatal("child should be marked active after explicit start")
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()

	nameData := EncodeServiceName("child")
	if err := WritePacket(conn, CmdLoadService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Release child — parent still requires it, so it should stay running
	if err := WritePacket(conn, CmdReleaseService, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("Expected ACK, got %d", rply)
	}

	if child.Record().IsMarkedActive() {
		t.Error("child should NOT be marked active after release")
	}
	if child.State() != service.StateStarted {
		t.Errorf("child should remain STARTED (parent still requires it), got %s", child.State())
	}
}

func TestListServices(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	// Add multiple services
	svc1 := service.NewInternalService(server.services, "svc-alpha")
	svc2 := service.NewInternalService(server.services, "svc-beta")
	server.services.AddService(svc1)
	server.services.AddService(svc2)
	server.services.StartService(svc1)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	if err := WritePacket(conn, CmdListServices, nil); err != nil {
		t.Fatalf("Write error: %v", err)
	}

	names := make(map[string]service.ServiceState)
	for {
		rply, payload := readReply(t, conn)
		if rply == RplyListDone {
			break
		}
		if rply != RplySvcInfo {
			t.Fatalf("Expected SvcInfo, got %d", rply)
		}
		entry, _, err := DecodeSvcInfo(payload)
		if err != nil {
			t.Fatalf("Decode error: %v", err)
		}
		names[entry.Name] = entry.State
	}

	if len(names) != 2 {
		t.Fatalf("Expected 2 services, got %d", len(names))
	}
	if names["svc-alpha"] != service.StateStarted {
		t.Fatalf("Expected svc-alpha STARTED, got %s", names["svc-alpha"])
	}
	if names["svc-beta"] != service.StateStopped {
		t.Fatalf("Expected svc-beta STOPPED, got %s", names["svc-beta"])
	}
}

func TestServiceStatus(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "status-svc")
	server.services.AddService(svc)
	server.services.StartService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Load to get handle
	nameData := EncodeServiceName("status-svc")
	if err := WritePacket(conn, CmdLoadService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("Expected ServiceRecord, got %d", rply)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Query status
	if err := WritePacket(conn, CmdServiceStatus, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err = ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if rply != RplyServiceStatus {
		t.Fatalf("Expected ServiceStatus, got %d", rply)
	}

	status, err := DecodeServiceStatus(payload)
	if err != nil {
		t.Fatalf("Decode error: %v", err)
	}

	if status.State != service.StateStarted {
		t.Fatalf("Expected STARTED, got %s", status.State)
	}
	if status.SvcType != service.TypeInternal {
		t.Fatalf("Expected TypeInternal, got %s", status.SvcType)
	}
}

func TestShutdown(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	var receivedShutdown service.ShutdownType
	server.ShutdownFunc = func(st service.ShutdownType, _ uint8) {
		receivedShutdown = st
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()

	payload := []byte{uint8(service.ShutdownPoweroff)}
	if err := WritePacket(conn, CmdShutdown, payload); err != nil {
		t.Fatalf("Write error: %v", err)
	}

	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("Expected ACK, got %d", rply)
	}

	if receivedShutdown != service.ShutdownPoweroff {
		t.Fatalf("Expected ShutdownPoweroff, got %s", receivedShutdown)
	}
}

func TestSetTrigger(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewTriggeredService(server.services, "trigger-svc")
	server.services.AddService(svc)
	server.services.StartService(svc)

	// Service should be in STARTING (waiting for trigger)
	if svc.State() != service.StateStarting {
		t.Fatalf("Expected STARTING, got %s", svc.State())
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Find the service to get handle
	nameData := EncodeServiceName("trigger-svc")
	if err := WritePacket(conn, CmdFindService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("Expected ServiceRecord, got %d", rply)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Set trigger
	trigPayload := make([]byte, 5)
	binary.LittleEndian.PutUint32(trigPayload, handle)
	trigPayload[4] = 1

	if err := WritePacket(conn, CmdSetTrigger, trigPayload); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("Expected ACK, got %d", rply)
	}

	if svc.State() != service.StateStarted {
		t.Fatalf("Expected STARTED after trigger, got %s", svc.State())
	}
}

func TestUntrigger(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewTriggeredService(server.services, "trigger-svc")
	server.services.AddService(svc)

	// Trigger and start
	svc.SetTrigger(true)
	server.services.StartService(svc)

	if svc.State() != service.StateStarted {
		t.Fatalf("Expected STARTED, got %s", svc.State())
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Find the service to get handle
	nameData := EncodeServiceName("trigger-svc")
	if err := WritePacket(conn, CmdFindService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("Expected ServiceRecord, got %d", rply)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Untrigger (set trigger = false)
	trigPayload := make([]byte, 5)
	binary.LittleEndian.PutUint32(trigPayload, handle)
	trigPayload[4] = 0

	if err := WritePacket(conn, CmdSetTrigger, trigPayload); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("Expected ACK, got %d", rply)
	}

	// Service should remain STARTED but trigger flag cleared
	if svc.State() != service.StateStarted {
		t.Fatalf("Expected STARTED after untrigger, got %s", svc.State())
	}
	if svc.IsTriggered() {
		t.Fatal("Expected IsTriggered() = false after untrigger")
	}
}

func TestCloseHandle(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "handle-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Load to get handle
	nameData := EncodeServiceName("handle-svc")
	if err := WritePacket(conn, CmdLoadService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("Expected ServiceRecord, got %d", rply)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Close handle
	if err := WritePacket(conn, CmdCloseHandle, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("Expected ACK, got %d", rply)
	}

	// Using closed handle should fail
	if err := WritePacket(conn, CmdStartService, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyBadReq {
		t.Fatalf("Expected BadReq for closed handle, got %d", rply)
	}
}

func TestMultipleConnections(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "multi-svc")
	server.services.AddService(svc)

	// Two concurrent connections
	conn1 := connectTest(t, sockPath)
	defer conn1.Close()
	conn2 := connectTest(t, sockPath)
	defer conn2.Close()

	// Both should be able to find the service
	nameData := EncodeServiceName("multi-svc")

	if err := WritePacket(conn1, CmdFindService, nameData); err != nil {
		t.Fatalf("Write error conn1: %v", err)
	}
	if err := WritePacket(conn2, CmdFindService, nameData); err != nil {
		t.Fatalf("Write error conn2: %v", err)
	}

	rply1, _, err := ReadPacket(conn1)
	if err != nil {
		t.Fatalf("Read error conn1: %v", err)
	}
	rply2, _, err := ReadPacket(conn2)
	if err != nil {
		t.Fatalf("Read error conn2: %v", err)
	}

	if rply1 != RplyServiceRecord {
		t.Fatalf("Conn1: expected ServiceRecord, got %d", rply1)
	}
	if rply2 != RplyServiceRecord {
		t.Fatalf("Conn2: expected ServiceRecord, got %d", rply2)
	}
}

func TestSocketCleanup(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "cleanup.socket")

	ss := service.NewServiceSet(&testLogger{})
	logger := logging.New(logging.LevelError)
	server := NewServer(ss, sockPath, logger)

	ctx := context.Background()
	if err := server.Start(ctx); err != nil {
		t.Fatalf("Start error: %v", err)
	}

	// Socket file should exist
	if _, err := os.Stat(sockPath); os.IsNotExist(err) {
		t.Fatal("Socket file should exist after start")
	}

	server.Stop()

	// Socket file should be cleaned up
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatal("Socket file should be removed after stop")
	}
}

func TestBadCommand(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Send an invalid command code
	if err := WritePacket(conn, 255, nil); err != nil {
		t.Fatalf("Write error: %v", err)
	}

	rply, _, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}

	if rply != RplyBadReq {
		t.Fatalf("Expected BadReq for invalid command, got %d", rply)
	}
}

// --- setenv / unsetenv / getallenv tests ---

func TestSetEnvAndGetAllEnv(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "env-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "env-svc")

	// Set two env vars
	payload := EncodeSetEnv(handle, "FOO", "bar", false)
	if err := WritePacket(conn, CmdSetEnv, payload); err != nil {
		t.Fatal(err)
	}
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("setenv FOO: expected ACK, got %d", rply)
	}

	payload = EncodeSetEnv(handle, "BAZ", "qux", false)
	WritePacket(conn, CmdSetEnv, payload)
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("setenv BAZ: expected ACK, got %d", rply)
	}

	// GetAllEnv
	WritePacket(conn, CmdGetAllEnv, EncodeHandle(handle))
	var data []byte
	rply, data = readReply(t, conn)
	if rply != RplyEnvList {
		t.Fatalf("getallenv: expected EnvList, got %d", rply)
	}
	env, err := DecodeEnvList(data)
	if err != nil {
		t.Fatal(err)
	}
	if env["FOO"] != "bar" || env["BAZ"] != "qux" {
		t.Fatalf("unexpected env: %v", env)
	}
	if len(env) != 2 {
		t.Fatalf("expected 2 env vars, got %d", len(env))
	}
}

func TestUnsetEnv(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "unset-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "unset-svc")

	// Set then unset
	WritePacket(conn, CmdSetEnv, EncodeSetEnv(handle, "KEY", "val", false))
	wantReply(t, conn, RplyACK)

	WritePacket(conn, CmdSetEnv, EncodeSetEnv(handle, "KEY", "", true))
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("unset: expected ACK, got %d", rply)
	}

	// Verify empty
	WritePacket(conn, CmdGetAllEnv, EncodeHandle(handle))
	var data []byte
	rply, data = readReply(t, conn)
	if rply != RplyEnvList {
		t.Fatalf("getallenv: expected EnvList, got %d", rply)
	}
	env, _ := DecodeEnvList(data)
	if len(env) != 0 {
		t.Fatalf("expected 0 env vars after unset, got %d", len(env))
	}
}

// --- reset-env tests ---

// TestResetEnvClearsAllVars: after several setenv calls, reset-env must
// drop every entry and getallenv must report an empty environment.
func TestResetEnvClearsAllVars(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "reset-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "reset-svc")

	WritePacket(conn, CmdSetEnv, EncodeSetEnv(handle, "FOO", "1", false))
	wantReply(t, conn, RplyACK)
	WritePacket(conn, CmdSetEnv, EncodeSetEnv(handle, "BAR", "2", false))
	wantReply(t, conn, RplyACK)

	WritePacket(conn, CmdResetEnv, EncodeHandle(handle))
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("reset-env: expected ACK, got %d", rply)
	}

	WritePacket(conn, CmdGetAllEnv, EncodeHandle(handle))
	rply, data := readReply(t, conn)
	if rply != RplyEnvList {
		t.Fatalf("getallenv: expected EnvList, got %d", rply)
	}
	env, _ := DecodeEnvList(data)
	if len(env) != 0 {
		t.Fatalf("expected 0 env vars after reset, got %d (%v)", len(env), env)
	}
}

// TestResetEnvBadHandle: reset-env on a bogus handle must NAK with BadReq
// rather than touching unrelated state.
func TestResetEnvBadHandle(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	conn := connectTest(t, sockPath)
	defer conn.Close()

	WritePacket(conn, CmdResetEnv, EncodeHandle(999))
	rply, _ := readReply(t, conn)
	if rply != RplyBadReq {
		t.Errorf("expected RplyBadReq, got %d", rply)
	}
}

// TestResetEnvGlobalRejected: handle 0 (global) must NAK — global reset
// would require snapshotting startup env and is not yet implemented.
func TestResetEnvGlobalRejected(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	conn := connectTest(t, sockPath)
	defer conn.Close()

	WritePacket(conn, CmdResetEnv, EncodeHandle(0))
	rply, _ := readReply(t, conn)
	if rply != RplyNAK {
		t.Errorf("expected RplyNAK for global handle, got %d", rply)
	}
}

// --- global setenv/unsetenv tests ---

func TestGlobalSetEnvAndGetAllEnv(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Set global env with handle=0
	payload := EncodeSetEnv(0, "GLOBAL_FOO", "gbar", false)
	if err := WritePacket(conn, CmdSetEnv, payload); err != nil {
		t.Fatal(err)
	}
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("global setenv: expected ACK, got %d", rply)
	}

	payload = EncodeSetEnv(0, "GLOBAL_BAZ", "gqux", false)
	WritePacket(conn, CmdSetEnv, payload)
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("global setenv BAZ: expected ACK, got %d", rply)
	}

	// GetAllEnv with handle=0 returns global env
	WritePacket(conn, CmdGetAllEnv, EncodeHandle(0))
	var data []byte
	rply, data = readReply(t, conn)
	if rply != RplyEnvList {
		t.Fatalf("global getallenv: expected EnvList, got %d", rply)
	}
	env, err := DecodeEnvList(data)
	if err != nil {
		t.Fatal(err)
	}
	if env["GLOBAL_FOO"] != "gbar" || env["GLOBAL_BAZ"] != "gqux" {
		t.Fatalf("unexpected global env: %v", env)
	}
}

func TestGlobalUnsetEnv(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Set then unset global
	WritePacket(conn, CmdSetEnv, EncodeSetEnv(0, "GKEY", "val", false))
	wantReply(t, conn, RplyACK)

	WritePacket(conn, CmdSetEnv, EncodeSetEnv(0, "GKEY", "", true))
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("global unset: expected ACK, got %d", rply)
	}

	// Verify empty
	WritePacket(conn, CmdGetAllEnv, EncodeHandle(0))
	var data []byte
	rply, data = readReply(t, conn)
	if rply != RplyEnvList {
		t.Fatalf("global getallenv: expected EnvList, got %d", rply)
	}
	env, _ := DecodeEnvList(data)
	if _, found := env["GKEY"]; found {
		t.Fatalf("expected GKEY to be unset, but got: %v", env)
	}
}

// --- protocol v5 tests ---

func TestListServices5(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc1 := service.NewInternalService(server.services, "v5-alpha")
	svc2 := service.NewInternalService(server.services, "v5-beta")
	server.services.AddService(svc1)
	server.services.AddService(svc2)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	if err := WritePacket(conn, CmdListServices5, nil); err != nil {
		t.Fatal(err)
	}

	var names []string
	for {
		rply, payload, err := ReadPacket(conn)
		if err != nil {
			t.Fatal(err)
		}
		if rply == RplyListDone {
			break
		}
		if rply != RplySvcInfo {
			t.Fatalf("expected SvcInfo, got %d", rply)
		}
		entry, _, err := DecodeSvcInfo5(payload)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, entry.Name)
	}

	if len(names) < 2 {
		t.Fatalf("expected at least 2 services, got %d", len(names))
	}

	found := 0
	for _, n := range names {
		if n == "v5-alpha" || n == "v5-beta" {
			found++
		}
	}
	if found != 2 {
		t.Fatalf("expected both v5-alpha and v5-beta, got names: %v", names)
	}
}

func TestServiceStatus5(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "v5-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "v5-svc")

	if err := WritePacket(conn, CmdServiceStatus5, EncodeHandle(handle)); err != nil {
		t.Fatal(err)
	}

	rply, payload := readReply(t, conn)
	if rply != RplyServiceStatus {
		t.Fatalf("expected ServiceStatus, got %d", rply)
	}

	status, err := DecodeServiceStatus5(payload)
	if err != nil {
		t.Fatal(err)
	}

	if status.State != service.ServiceState(service.StateStopped) {
		t.Fatalf("expected stopped state, got %d", status.State)
	}
	if status.StopReason != uint8(service.ReasonNormal) {
		t.Fatalf("expected normal stop reason, got %d", status.StopReason)
	}
}

func TestServiceEvent5Notification(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "event5-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "event5-svc")

	// Start service — triggers events + ACK
	WritePacket(conn, CmdStartService, EncodeHandle(handle))

	// Read all packets — expect v5 event, v4 event, and ACK in some order
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	defer conn.SetReadDeadline(time.Time{})

	var gotV5, gotV4, gotACK bool
	var v5Payload []byte
	for i := 0; i < 3; i++ {
		rply, payload, err := ReadPacket(conn)
		if err != nil {
			t.Fatalf("Read error on packet %d: %v", i, err)
		}
		switch rply {
		case InfoServiceEvent5:
			gotV5 = true
			v5Payload = payload
		case InfoServiceEvent:
			gotV4 = true
		case RplyACK:
			gotACK = true
		default:
			t.Fatalf("unexpected packet type %d", rply)
		}
	}

	if !gotV5 {
		t.Fatal("did not receive InfoServiceEvent5")
	}
	if !gotV4 {
		t.Fatal("did not receive InfoServiceEvent")
	}
	if !gotACK {
		t.Fatal("did not receive ACK")
	}

	// Validate v5 payload
	if len(v5Payload) < 19 {
		t.Fatalf("v5 event payload too short: %d", len(v5Payload))
	}
	h5, evt5, _, err := DecodeServiceEvent5(v5Payload)
	if err != nil {
		t.Fatal(err)
	}
	if h5 != handle {
		t.Fatalf("wrong handle in v5 event: %d", h5)
	}
	if evt5 != SvcEventStarted {
		t.Fatalf("expected STARTED event, got %d", evt5)
	}
}

// --- add-dep / rm-dep tests ---

func TestAddDepAndRmDep(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	parent := service.NewInternalService(server.services, "dep-parent")
	child := service.NewInternalService(server.services, "dep-child")
	server.services.AddService(parent)
	server.services.AddService(child)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	hParent := findHandle(t, conn, "dep-parent")
	hChild := findHandle(t, conn, "dep-child")

	// Add waits-for dep
	payload := EncodeDepRequest(hParent, hChild, uint8(service.DepWaitsFor))
	WritePacket(conn, CmdAddDep, payload)
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("add-dep: expected ACK, got %d", rply)
	}

	// Verify dep exists
	deps := parent.Record().Dependencies()
	found := false
	for _, d := range deps {
		if d.To == child && d.DepType == service.DepWaitsFor {
			found = true
		}
	}
	if !found {
		t.Fatal("waits-for dependency not found after add-dep")
	}

	// Remove dep
	WritePacket(conn, CmdRmDep, payload)
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("rm-dep: expected ACK, got %d", rply)
	}

	// Verify dep removed
	deps = parent.Record().Dependencies()
	for _, d := range deps {
		if d.To == child && d.DepType == service.DepWaitsFor {
			t.Fatal("waits-for dependency should be removed")
		}
	}
}

func TestRmDepV7ReturnsStatus(t *testing.T) {
	// dinit 2b25539 parity: REM_DEP_V7 answers with the target's
	// status inline so `slinitctl disable`/`rm-dep` can wait race-
	// free for the target to reach STOPPED without a follow-up query.
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	parent := service.NewInternalService(server.services, "v7-parent")
	child := service.NewInternalService(server.services, "v7-child")
	server.services.AddService(parent)
	server.services.AddService(child)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	hParent := findHandle(t, conn, "v7-parent")
	hChild := findHandle(t, conn, "v7-child")

	// Establish then remove via V7.
	payload := EncodeDepRequest(hParent, hChild, uint8(service.DepWaitsFor))
	WritePacket(conn, CmdAddDep, payload)
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("add-dep: expected ACK, got %d", rply)
	}

	WritePacket(conn, CmdRmDepV7, payload)
	rply, replyPayload := readReply(t, conn)
	if rply != RplyServiceStatus {
		t.Fatalf("rm-dep V7: expected RplyServiceStatus, got %d", rply)
	}
	// Wire: [dep_exists(1B)][status_v6(≥1B)]. After a successful
	// remove dep_exists is always 0.
	if len(replyPayload) < 2 {
		t.Fatalf("rm-dep V7: reply too short (%d bytes)", len(replyPayload))
	}
	if replyPayload[0] != 0 {
		t.Errorf("rm-dep V7: dep_exists byte = %d, want 0 after successful remove", replyPayload[0])
	}
	// The dep must actually be removed from the record.
	for _, d := range parent.Record().Dependencies() {
		if d.To == child && d.DepType == service.DepWaitsFor {
			t.Fatal("waits-for dep still present after CmdRmDepV7")
		}
	}
}

func TestRmDepV7NakOnMissingDep(t *testing.T) {
	// V7 must still NAK when the dep never existed — the inline-status
	// reply is only for the success path.
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	a := service.NewInternalService(server.services, "v7nak-a")
	b := service.NewInternalService(server.services, "v7nak-b")
	server.services.AddService(a)
	server.services.AddService(b)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	hA := findHandle(t, conn, "v7nak-a")
	hB := findHandle(t, conn, "v7nak-b")

	payload := EncodeDepRequest(hA, hB, uint8(service.DepRegular))
	WritePacket(conn, CmdRmDepV7, payload)
	rply, _ := readReply(t, conn)
	if rply != RplyNAK {
		t.Fatalf("rm-dep V7 on missing dep: expected NAK, got %d", rply)
	}
}

func TestDisableServiceV7ReturnsStatus(t *testing.T) {
	// Slinit-native V7 wire: atomic rm-dep + persistDisable +
	// StopService, plus inline status so slinitctl disable can wait
	// race-free. Mirrors CmdEnableServiceV7 / CmdRmDepV7 patterns.
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	boot := service.NewInternalService(server.services, "boot")
	child := service.NewInternalService(server.services, "v7dis-child")
	server.services.AddService(boot)
	server.services.AddService(child)
	server.services.SetBootServiceName("boot")

	// Pre-existing waits-for dep boot → child
	boot.Record().AddDep(child, service.DepWaitsFor)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	hChild := findHandle(t, conn, "v7dis-child")

	WritePacket(conn, CmdDisableServiceV7, EncodeHandle(hChild))
	rply, payload := readReply(t, conn)
	if rply != RplyServiceStatus {
		t.Fatalf("disable V7: expected RplyServiceStatus, got %d", rply)
	}
	// Wire: [dep_exists(1B)][status_v6(≥1B)]. dep_exists = 0.
	if len(payload) < 2 {
		t.Fatalf("disable V7: reply too short (%d bytes)", len(payload))
	}
	if payload[0] != 0 {
		t.Errorf("disable V7: dep_exists = %d, want 0", payload[0])
	}
	// The dep must be gone in-memory.
	for _, d := range boot.Record().Dependencies() {
		if d.To == child && d.DepType == service.DepWaitsFor {
			t.Fatal("waits-for dep still present after CmdDisableServiceV7")
		}
	}
}

// What enable and disable do, each measured against dinit 0.23.0.
func TestEnableDisableHoldThroughTheEdge(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	add := func(name string) *service.InternalService {
		s := service.NewInternalService(server.services, name)
		server.services.AddService(s)
		return s
	}
	boot, off := add("boot"), add("off")
	alone, explicit, required, holder, downfrom, stopped, late :=
		add("alone"), add("explicit"), add("required"), add("holder"), add("downfrom"), add("stopped"), add("late")
	server.services.SetBootServiceName("boot")
	server.services.StartService(boot)

	// A connection per request, skipping events: holding a handle subscribes
	// to them, and they come ahead of the reply.
	request := func(cmd uint8, names ...string) {
		t.Helper()
		conn := connectTest(t, sockPath)
		defer conn.Close()
		var payload []byte
		for _, n := range names {
			payload = append(payload, EncodeHandle(findHandle(t, conn, n))...)
		}
		WritePacket(conn, cmd, payload)
		for {
			rply, _ := readReply(t, conn)
			if rply == InfoServiceEvent || rply == InfoServiceEvent5 {
				continue
			}
			if rply != RplyServiceStatus {
				t.Fatalf("%v: reply %d", names, rply)
			}
			return
		}
	}
	enable := func(names ...string) { t.Helper(); request(CmdEnableServiceV7, names...) }
	disable := func(name string) { t.Helper(); request(CmdDisableServiceV7, name) }
	want := func(what string, s service.Service, st service.ServiceState) {
		t.Helper()
		if s.State() != st {
			t.Errorf("%s: %s is %v, want %v", what, s.Name(), s.State(), st)
		}
	}

	enable("alone")
	want("enable", alone, service.StateStarted)
	disable("alone")
	want("disable with only the edge holding it", alone, service.StateStopped)

	server.services.StartService(explicit)
	enable("explicit")
	disable("explicit")
	want("disable of an explicit start", explicit, service.StateStarted)

	holder.Record().AddDep(required, service.DepRegular)
	enable("required")
	server.services.StartService(holder)
	disable("required")
	want("disable of what another requires", required, service.StateStarted)
	want("disable of what another requires", holder, service.StateStarted)

	enable("late")
	server.services.StartService(late)
	disable("late")
	want("disable after a start of what was already up", late, service.StateStarted)

	enable("downfrom", "off")
	want("enable from a stopped service", off, service.StateStopped)
	want("enable from a stopped service", downfrom, service.StateStopped)

	enable("stopped")
	server.services.StopService(stopped)
	want("setup", stopped, service.StateStopped)
	enable("stopped")
	want("enable of what is enabled and stopped", stopped, service.StateStopped)
}

// A start of a service already up still takes effect, and answers as before.
func TestStartOfAStartedServiceHolds(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	dep := service.NewInternalService(server.services, "held")
	top := service.NewInternalService(server.services, "top")
	refuser := service.NewInternalService(server.services, "refuser")
	refuser.Record().SetRefuseManualStart(true)
	for _, s := range []service.Service{dep, top, refuser} {
		server.services.AddService(s)
	}
	top.Record().AddDep(dep, service.DepRegular)
	top.Record().AddDep(refuser, service.DepRegular)
	server.services.StartService(top)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	WritePacket(conn, CmdStartService, append(EncodeHandle(findHandle(t, conn, "held")), 0))
	if rply, _ := readReply(t, conn); rply != RplyAlreadySS {
		t.Errorf("reply %d, want already started", rply)
	}
	WritePacket(conn, CmdStartService, append(EncodeHandle(findHandle(t, conn, "refuser")), 0))
	if rply, _ := readReply(t, conn); rply != RplyAlreadySS {
		t.Errorf("refuse-manual-start, already up: reply %d", rply)
	}

	server.services.StopService(top)
	if dep.State() != service.StateStarted {
		t.Errorf("held is %v: the start did not hold it once its dependent left", dep.State())
	}
	if refuser.State() != service.StateStopped {
		t.Errorf("refuser is %v: a refused start held it", refuser.State())
	}
}

// A restart of a running service that refuses a manual start is refused
// before anything is stopped, as systemd does: the stop half used to
// run, take the service and its dependents down, and the start half was
// then refused, so the service stayed down.
func TestRestartOfRefuseManualStartStopsNothing(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	refuser := service.NewInternalService(server.services, "refuser")
	refuser.Record().SetRefuseManualStart(true)
	top := service.NewInternalService(server.services, "top")
	server.services.AddService(refuser)
	server.services.AddService(top)
	top.Record().AddDep(refuser, service.DepRegular)
	server.services.StartService(top)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	h := findHandle(t, conn, "refuser")
	for name, flags := range map[string]uint8{
		"client restart (stop half)": StopFlagRestarting,
		"daemon restart":             0x04,
		"daemon restart, forced":     0x04 | 0x02,
	} {
		WritePacket(conn, CmdStopService, append(EncodeHandle(h), flags))
		if rply, _ := readReply(t, conn); rply != RplyManualRefused {
			t.Errorf("%s: reply %d, want manual-refused", name, rply)
		}
		if refuser.State() != service.StateStarted || top.State() != service.StateStarted {
			t.Fatalf("%s: refuser is %v and its dependent %v: something was stopped", name, refuser.State(), top.State())
		}
	}

	// A plain stop is not a restart: it still works.
	WritePacket(conn, CmdStopService, append(EncodeHandle(h), 0))
	if rply, _ := readReply(t, conn); rply != RplyACK {
		t.Errorf("plain stop: reply %d, want ACK", rply)
	}
}

func TestQueryServiceLoadDirEmpty(t *testing.T) {
	// Programmatically-added services have no ServiceDir → count=0.
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "no-dir-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	h := findHandle(t, conn, "no-dir-svc")

	WritePacket(conn, CmdQueryServiceLoadDir, EncodeHandle(h))
	rply, payload := readReply(t, conn)
	if rply != RplyServiceDscDir {
		t.Fatalf("expected RplyServiceDscDir, got %d", rply)
	}
	if len(payload) < 2 {
		t.Fatal("reply too short")
	}
	if got := binary.LittleEndian.Uint16(payload[:2]); got != 0 {
		t.Errorf("count = %d, want 0 for service without on-disk dir", got)
	}
}

func TestRmDepNotFound(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc1 := service.NewInternalService(server.services, "rm-a")
	svc2 := service.NewInternalService(server.services, "rm-b")
	server.services.AddService(svc1)
	server.services.AddService(svc2)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	h1 := findHandle(t, conn, "rm-a")
	h2 := findHandle(t, conn, "rm-b")

	// Try to remove non-existent dep
	payload := EncodeDepRequest(h1, h2, uint8(service.DepRegular))
	WritePacket(conn, CmdRmDep, payload)
	rply, _ := readReply(t, conn)
	if rply != RplyNAK {
		t.Fatalf("rm-dep non-existent: expected NAK, got %d", rply)
	}
}

// --- enable / disable tests ---

func TestEnableService(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	boot := service.NewInternalService(server.services, "boot")
	server.services.AddService(boot)
	server.services.SetBootServiceName("boot")
	server.services.StartService(boot)

	target := service.NewInternalService(server.services, "target-svc")
	server.services.AddService(target)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "target-svc")

	// Enable
	WritePacket(conn, CmdEnableService, EncodeHandle(handle))
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("enable: expected ACK, got %d", rply)
	}

	// Verify: boot should have waits-for dep to target
	deps := boot.Record().Dependencies()
	found := false
	for _, d := range deps {
		if d.To == target && d.DepType == service.DepWaitsFor {
			found = true
		}
	}
	if !found {
		t.Fatal("boot should have waits-for dep to target after enable")
	}

	// Target should be started
	if target.State() != service.StateStarted {
		t.Fatalf("target should be STARTED after enable, got %v", target.State())
	}
}

func TestDisableService(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	boot := service.NewInternalService(server.services, "boot")
	server.services.AddService(boot)
	server.services.SetBootServiceName("boot")
	server.services.StartService(boot)

	target := service.NewInternalService(server.services, "target-svc")
	server.services.AddService(target)
	server.services.StartService(target)

	// Add waits-for first (simulating enabled state)
	boot.Record().AddDep(target, service.DepWaitsFor)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "target-svc")

	// Disable
	WritePacket(conn, CmdDisableService, EncodeHandle(handle))
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("disable: expected ACK, got %d", rply)
	}

	// Verify: boot should NOT have waits-for dep to target
	deps := boot.Record().Dependencies()
	for _, d := range deps {
		if d.To == target && d.DepType == service.DepWaitsFor {
			t.Fatal("boot should not have waits-for dep to target after disable")
		}
	}
}

// TestEnablePersistsViaSymlink verifies that an online enable creates a
// waits-for.d/<target> symlink in the source service's load directory,
// matching dinit's behaviour and allowing the enable to survive a
// daemon restart.
func TestEnablePersistsViaSymlink(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	// Simulate a service that was loaded from disk by giving "boot" a
	// service-dir. The persistence helper keys off ServiceDir().
	bootDir := t.TempDir()
	boot := service.NewInternalService(server.services, "boot")
	boot.Record().SetServiceDir(bootDir)
	server.services.AddService(boot)
	server.services.SetBootServiceName("boot")
	server.services.StartService(boot)

	target := service.NewInternalService(server.services, "target-svc")
	server.services.AddService(target)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "target-svc")
	WritePacket(conn, CmdEnableService, EncodeHandle(handle))
	if rply, _ := readReply(t, conn); rply != RplyACK {
		t.Fatalf("enable: expected ACK, got %d", rply)
	}

	link := filepath.Join(bootDir, "waits-for.d", "target-svc")
	dest, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("expected symlink at %s: %v", link, err)
	}
	if want := filepath.Join("..", "target-svc"); dest != want {
		t.Errorf("symlink target: got %q, want %q", dest, want)
	}

	// A second enable must not error or duplicate the link.
	handle2 := findHandle(t, conn, "target-svc")
	WritePacket(conn, CmdEnableService, EncodeHandle(handle2))
	if rply, _ := readReply(t, conn); rply != RplyACK {
		t.Fatalf("second enable: expected ACK, got %d", rply)
	}

	// And the disable path must remove it.
	WritePacket(conn, CmdDisableService, EncodeHandle(handle2))
	if rply, _ := readReply(t, conn); rply != RplyACK {
		t.Fatalf("disable: expected ACK, got %d", rply)
	}
	if _, err := os.Lstat(link); !os.IsNotExist(err) {
		t.Errorf("expected symlink removed, lstat err = %v", err)
	}
}

// A persist that fails must be reported, and a repeated enable must retry
// it. persistEnable used to run only when the runtime edge was new, so once
// the edge was in, no enable could ever write the link, and the failure
// itself reached the client as a plain ACK.
func TestEnableRetriesFailedPersist(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	bootDir := t.TempDir()
	boot := service.NewInternalService(server.services, "boot")
	boot.Record().SetServiceDir(bootDir)
	server.services.AddService(boot)
	server.services.SetBootServiceName("boot")
	server.services.StartService(boot)

	target := service.NewInternalService(server.services, "target-svc")
	server.services.AddService(target)

	// A file where waits-for.d should be: MkdirAll fails, even as root.
	waitsDir := filepath.Join(bootDir, "waits-for.d")
	if err := os.WriteFile(waitsDir, nil, 0644); err != nil {
		t.Fatal(err)
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()
	handle := findHandle(t, conn, "target-svc")

	WritePacket(conn, CmdEnableService, EncodeHandle(handle))
	rply, payload := readReply(t, conn)
	if rply != RplyNAK {
		t.Errorf("enable with persist failing: rply=%d, want NAK", rply)
	}
	if !strings.Contains(string(payload), "persistent enable failed") {
		t.Errorf("NAK payload %q does not say the persist failed", payload)
	}
	if target.State() != service.StateStarted {
		t.Errorf("runtime enable should still start the target, state %v", target.State())
	}

	// Fix the cause and enable again: the link must be written now.
	if err := os.Remove(waitsDir); err != nil {
		t.Fatal(err)
	}
	WritePacket(conn, CmdEnableService, EncodeHandle(handle))
	if rply, _ := readReply(t, conn); rply != RplyACK {
		t.Fatalf("second enable: rply=%d, want ACK", rply)
	}
	if _, err := os.Readlink(filepath.Join(waitsDir, "target-svc")); err != nil {
		t.Fatalf("repeated enable did not persist the link: %v", err)
	}
}

// TestEnableWithoutServiceDirNoOp verifies that enabling a programmatic
// (non-disk-backed) service does not error and does not try to write
// anywhere.
func TestEnableWithoutServiceDirNoOp(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	// boot deliberately has no ServiceDir.
	boot := service.NewInternalService(server.services, "boot")
	server.services.AddService(boot)
	server.services.SetBootServiceName("boot")
	server.services.StartService(boot)

	target := service.NewInternalService(server.services, "target-svc")
	server.services.AddService(target)

	conn := connectTest(t, sockPath)
	defer conn.Close()
	handle := findHandle(t, conn, "target-svc")
	WritePacket(conn, CmdEnableService, EncodeHandle(handle))
	if rply, _ := readReply(t, conn); rply != RplyACK {
		t.Fatalf("enable: expected ACK, got %d", rply)
	}
}

func TestEnableNoBootService(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "no-boot-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "no-boot-svc")

	// Enable without boot service → NAK
	WritePacket(conn, CmdEnableService, EncodeHandle(handle))
	rply, _ := readReply(t, conn)
	if rply != RplyNAK {
		t.Fatalf("enable without boot: expected NAK, got %d", rply)
	}
}

// findHandle is a test helper that resolves a service name to a handle.
func findHandle(t *testing.T, conn net.Conn, name string) uint32 {
	t.Helper()
	if err := WritePacket(conn, CmdFindService, EncodeServiceName(name)); err != nil {
		t.Fatalf("find %s: write error: %v", name, err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("find %s: read error: %v", name, err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("find %s: expected ServiceRecord, got %d", name, rply)
	}
	h, err := DecodeHandle(payload[1:]) // skip state byte
	if err != nil {
		t.Fatalf("find %s: decode handle: %v", name, err)
	}
	return h
}

// --- PREACK tests ---

func TestPreACKOnStop(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "preack-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Load and start service
	nameData := EncodeServiceName("preack-svc")
	WritePacket(conn, CmdLoadService, nameData)
	_, payload, _ := ReadPacket(conn)
	handle := binary.LittleEndian.Uint32(payload[1:5])

	WritePacket(conn, CmdStartService, EncodeHandle(handle))
	wantReply(t, conn, RplyACK)

	// Stop with PREACK flag (bit 7 = 0x80) + restart (bit 2 = 0x04)
	stopPayload := make([]byte, 5)
	binary.LittleEndian.PutUint32(stopPayload, handle)
	stopPayload[4] = 0x80 | 0x04 // preack + restart
	WritePacket(conn, CmdStopService, stopPayload)

	// First reply should be PREACK
	rply, _, err := ReadPacket(conn)
	if err != nil {
		t.Fatal(err)
	}
	if rply != RplyPreACK {
		t.Fatalf("expected PREACK (%d), got %d", RplyPreACK, rply)
	}

	// Then the main ACK (skip any info packets)
	rply2, _ := readReply(t, conn)
	if rply2 != RplyACK {
		t.Fatalf("expected ACK after PREACK, got %d", rply2)
	}
}

func TestNoPreACKWithoutFlag(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "no-preack-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	nameData := EncodeServiceName("no-preack-svc")
	WritePacket(conn, CmdLoadService, nameData)
	_, payload, _ := ReadPacket(conn)
	handle := binary.LittleEndian.Uint32(payload[1:5])

	WritePacket(conn, CmdStartService, EncodeHandle(handle))
	wantReply(t, conn, RplyACK)

	// Stop without PREACK flag
	WritePacket(conn, CmdStopService, EncodeHandle(handle))

	// Should get ACK directly (no PREACK)
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("expected ACK, got %d", rply)
	}
}

func TestPinnedStoppedReply(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "pinned-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	nameData := EncodeServiceName("pinned-svc")
	WritePacket(conn, CmdLoadService, nameData)
	_, payload, _ := ReadPacket(conn)
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Stop with pin
	stopPayload := make([]byte, 5)
	binary.LittleEndian.PutUint32(stopPayload, handle)
	stopPayload[4] = 0x01 // pin
	WritePacket(conn, CmdStopService, stopPayload)
	// Already stopped, and pinned all the same: the pin must not be
	// lost because there was nothing to stop.
	if rply, _ := readReply(t, conn); rply != RplyAlreadySS {
		t.Fatalf("stop --pin of a stopped service: reply %d, want AlreadySS", rply)
	}

	// Try to start — should get PinnedStopped
	WritePacket(conn, CmdStartService, EncodeHandle(handle))
	rply, _ := readReply(t, conn)
	if rply != RplyPinnedStopped {
		t.Fatalf("expected PinnedStopped (%d), got %d", RplyPinnedStopped, rply)
	}
}

func TestPinnedStartedReply(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "pinstart-svc")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	nameData := EncodeServiceName("pinstart-svc")
	WritePacket(conn, CmdLoadService, nameData)
	_, payload, _ := ReadPacket(conn)
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Start with pin
	startPayload := make([]byte, 5)
	binary.LittleEndian.PutUint32(startPayload, handle)
	startPayload[4] = 0x01 // pin
	WritePacket(conn, CmdStartService, startPayload)
	wantReply(t, conn, RplyACK)

	// Try to stop (non-force) — should get PinnedStarted
	WritePacket(conn, CmdStopService, EncodeHandle(handle))
	rply, _ := readReply(t, conn)
	if rply != RplyPinnedStarted {
		t.Fatalf("expected PinnedStarted (%d), got %d", RplyPinnedStarted, rply)
	}

	// Forced: refused too. It was ACKed, and nothing stopped: ForcedStop
	// leaves a start-pinned service up, and the client waited for good.
	forced := append(EncodeHandle(handle), 0x02)
	WritePacket(conn, CmdStopService, forced)
	if rply, _ := readReply(t, conn); rply != RplyPinnedStarted {
		t.Fatalf("forced stop of a pinned service: reply %d, want PinnedStarted (%d)", rply, RplyPinnedStarted)
	}
	if st := svc.State(); st != service.StateStarted {
		t.Errorf("state %v after the refused stop, want STARTED", st)
	}
}

func TestQueryDependencies(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	parent := service.NewInternalService(server.services, "graph-parent")
	child1 := service.NewInternalService(server.services, "graph-child1")
	child2 := service.NewInternalService(server.services, "graph-child2")
	server.services.AddService(parent)
	server.services.AddService(child1)
	server.services.AddService(child2)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	hParent := findHandle(t, conn, "graph-parent")
	hChild1 := findHandle(t, conn, "graph-child1")
	hChild2 := findHandle(t, conn, "graph-child2")

	// Add two deps: parent → child1 (regular), parent → child2 (soft)
	WritePacket(conn, CmdAddDep, EncodeDepRequest(hParent, hChild1, uint8(service.DepRegular)))
	rply, _ := readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("add-dep regular: expected ACK, got %d", rply)
	}
	WritePacket(conn, CmdAddDep, EncodeDepRequest(hParent, hChild2, uint8(service.DepSoft)))
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("add-dep soft: expected ACK, got %d", rply)
	}

	// Query forward dependencies
	WritePacket(conn, CmdQueryDependencies, EncodeHandle(hParent))
	rply, payload := readReply(t, conn)
	if rply != RplyDependencies {
		t.Fatalf("expected RplyDependencies (%d), got %d", RplyDependencies, rply)
	}

	if len(payload) < 4 {
		t.Fatalf("payload too short: %d", len(payload))
	}
	count := int(binary.LittleEndian.Uint32(payload))
	if count != 2 {
		t.Fatalf("expected 2 dependencies, got %d", count)
	}

	// Parse deps: each is handle(4) + depType(1)
	off := 4
	type depInfo struct {
		handle  uint32
		depType service.DependencyType
	}
	var deps []depInfo
	for i := 0; i < count; i++ {
		if len(payload) < off+5 {
			t.Fatalf("truncated at dep %d", i)
		}
		h := binary.LittleEndian.Uint32(payload[off:])
		dt := service.DependencyType(payload[off+4])
		deps = append(deps, depInfo{handle: h, depType: dt})
		off += 5
	}

	// Resolve handle names
	foundRegular := false
	foundSoft := false
	for _, d := range deps {
		WritePacket(conn, CmdQueryServiceName, EncodeHandle(d.handle))
		rply, namePayload := readReply(t, conn)
		if rply != RplyServiceName {
			continue
		}
		name, _, _ := DecodeServiceName(namePayload)
		if name == "graph-child1" && d.depType == service.DepRegular {
			foundRegular = true
		}
		if name == "graph-child2" && d.depType == service.DepSoft {
			foundSoft = true
		}
	}

	if !foundRegular {
		t.Error("regular dependency on graph-child1 not found")
	}
	if !foundSoft {
		t.Error("soft dependency on graph-child2 not found")
	}
}

func TestQueryDependenciesEmpty(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svc := service.NewInternalService(server.services, "no-deps")
	server.services.AddService(svc)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	handle := findHandle(t, conn, "no-deps")
	WritePacket(conn, CmdQueryDependencies, EncodeHandle(handle))
	rply, payload := readReply(t, conn)
	if rply != RplyDependencies {
		t.Fatalf("expected RplyDependencies, got %d", rply)
	}
	if len(payload) < 4 {
		t.Fatalf("payload too short")
	}
	count := binary.LittleEndian.Uint32(payload)
	if count != 0 {
		t.Errorf("expected 0 dependencies, got %d", count)
	}
}

// A global setenv whose key holds '=' crashed PID 1: the env index is
// keyed by the text before the first '=', so after an unset moved the
// entry, the next set of that key indexed past the slice. Keys and
// values that cannot be a process environment entry are now refused.
func TestSetEnvRejectsUnusableAssignments(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	conn := connectTest(t, sockPath)
	defer conn.Close()

	send := func(key, val string, unset bool) uint8 {
		t.Helper()
		if err := WritePacket(conn, CmdSetEnv, EncodeSetEnv(0, key, val, unset)); err != nil {
			t.Fatal(err)
		}
		r, _ := readReply(t, conn)
		return r
	}
	if r := send("X", "1", false); r != RplyACK {
		t.Fatalf("setenv X=1: reply %d, want ACK", r)
	}
	for _, kv := range [][2]string{{"A=B", "C"}, {"", "v"}, {"K\x00", "v"}, {"K", "v\x00w"}} {
		if r := send(kv[0], kv[1], false); r != RplyBadReq {
			t.Errorf("setenv %q=%q: reply %d, want BADREQ", kv[0], kv[1], r)
		}
	}
	// The sequence that used to panic.
	send("X", "", true)
	send("A=B", "D", false)
	if r := send("Y", "2", false); r != RplyACK {
		t.Fatalf("setenv Y=2 after the rejected keys: reply %d", r)
	}
	for _, e := range server.services.GlobalEnv() {
		if strings.HasPrefix(e, "A=") || strings.HasPrefix(e, "=") || strings.ContainsRune(e, 0) {
			t.Errorf("unusable entry reached the global env: %q", e)
		}
	}
}

// readLogFileTail read a log path pointing at /dev/zero until PID 1 ran
// out of memory, and blocked for ever on a FIFO. It now reads regular
// files only, never past max.
func TestReadLogFileTailRefusesNonRegular(t *testing.T) {
	dir := t.TempDir()
	zero := filepath.Join(dir, "zero")
	if err := os.Symlink("/dev/zero", zero); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{zero, fifo} {
		done := make(chan error, 1)
		go func() {
			data, err := readLogFileTail(p, 4096)
			if err == nil && len(data) > 4096 {
				err = fmt.Errorf("read %d bytes, max 4096", len(data))
			} else if err == nil {
				err = fmt.Errorf("no error for a non-regular file")
			} else {
				err = nil
			}
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("%s: %v", p, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: readLogFileTail still blocked after 2s", p)
		}
	}

	// A regular file is still read, tail only.
	reg := filepath.Join(dir, "log")
	if err := os.WriteFile(reg, []byte("one\ntwo\nthree\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if data, err := readLogFileTail(reg, 8); err != nil || string(data) != "three\n" {
		t.Errorf("regular file tail = %q, %v; want \"three\\n\"", data, err)
	}
}
