package control

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestReloadStoppedService(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	// Set up a DirLoader with a temp service dir
	svcDir := t.TempDir()
	loader := config.NewDirLoader(server.services, []string{svcDir})
	server.services.SetLoader(loader)

	// Write initial service file
	if err := os.WriteFile(filepath.Join(svcDir, "reload-svc"), []byte("type = internal\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Load the service
	svc, err := loader.LoadService("reload-svc")
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}
	_ = svc

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Get handle
	nameData := EncodeServiceName("reload-svc")
	if err := WritePacket(conn, CmdLoadService, nameData); err != nil {
		t.Fatalf("Write error: %v", err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatalf("Read error: %v", err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("expected RplyServiceRecord, got %d", rply)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Modify the file
	if err := os.WriteFile(filepath.Join(svcDir, "reload-svc"), []byte("type = internal\nrestart = true\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Send reload command
	if err := WritePacket(conn, CmdReloadService, EncodeHandle(handle)); err != nil {
		t.Fatalf("Write error: %v", err)
	}

	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("expected ACK, got %d", rply)
	}
}

func TestReloadStartedService(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svcDir := t.TempDir()
	loader := config.NewDirLoader(server.services, []string{svcDir})
	server.services.SetLoader(loader)

	if err := os.WriteFile(filepath.Join(svcDir, "started-svc"), []byte("type = internal\n"), 0644); err != nil {
		t.Fatal(err)
	}

	svc, err := loader.LoadService("started-svc")
	if err != nil {
		t.Fatalf("load failed: %v", err)
	}

	// Start the service
	server.services.StartService(svc)
	if svc.State() != service.StateStarted {
		t.Fatalf("expected STARTED, got %d", svc.State())
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Get handle
	nameData := EncodeServiceName("started-svc")
	if err := WritePacket(conn, CmdLoadService, nameData); err != nil {
		t.Fatal(err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatal(err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("expected RplyServiceRecord, got %d", rply)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Modify file (same type, allowed change)
	if err := os.WriteFile(filepath.Join(svcDir, "started-svc"), []byte("type = internal\nrestart = true\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Reload
	if err := WritePacket(conn, CmdReloadService, EncodeHandle(handle)); err != nil {
		t.Fatal(err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyACK {
		t.Fatalf("expected ACK for started reload, got %d", rply)
	}
}

func TestReloadWrongState(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	// Use an InternalService with unresolved dependency to keep it in STARTING
	svcDep := service.NewInternalService(server.services, "dep-svc")
	server.services.AddService(svcDep)

	svc := service.NewInternalService(server.services, "starting-svc")
	server.services.AddService(svc)
	svc.Record().AddDep(svcDep, service.DepRegular)

	// Start without processing queues - service stays in STARTING
	// because dependency is not started yet
	svc.Start()

	if svc.State() != service.StateStarting {
		t.Fatalf("expected STARTING, got %d", svc.State())
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Get handle
	nameData := EncodeServiceName("starting-svc")
	if err := WritePacket(conn, CmdFindService, nameData); err != nil {
		t.Fatal(err)
	}
	rply, payload, err := ReadPacket(conn)
	if err != nil {
		t.Fatal(err)
	}
	if rply != RplyServiceRecord {
		t.Fatalf("expected RplyServiceRecord, got %d", rply)
	}
	handle := binary.LittleEndian.Uint32(payload[1:5])

	// Reload should fail (wrong state)
	if err := WritePacket(conn, CmdReloadService, EncodeHandle(handle)); err != nil {
		t.Fatal(err)
	}
	rply, _ = readReply(t, conn)
	if rply != RplyNAK {
		t.Fatalf("expected NAK for STARTING state, got %d", rply)
	}
}

func TestReloadInvalidHandle(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	conn := connectTest(t, sockPath)
	defer conn.Close()

	// Send reload with an invalid handle
	if err := WritePacket(conn, CmdReloadService, EncodeHandle(999)); err != nil {
		t.Fatal(err)
	}
	rply, _ := readReply(t, conn)
	if rply != RplyBadReq {
		t.Fatalf("expected BadReq for invalid handle, got %d", rply)
	}
}

func TestReloadAllNoLoader(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	// No loader set: reload-all must NAK.

	conn := connectTest(t, sockPath)
	defer conn.Close()

	if err := WritePacket(conn, CmdReloadAll, nil); err != nil {
		t.Fatal(err)
	}
	rply, _ := readReply(t, conn)
	if rply != RplyNAK {
		t.Fatalf("expected NAK without loader, got %d", rply)
	}
}

func TestReloadAllEmpty(t *testing.T) {
	// Loader set but no services loaded — must succeed with 0/0.
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svcDir := t.TempDir()
	loader := config.NewDirLoader(server.services, []string{svcDir})
	server.services.SetLoader(loader)

	conn := connectTest(t, sockPath)
	defer conn.Close()

	if err := WritePacket(conn, CmdReloadAll, nil); err != nil {
		t.Fatal(err)
	}
	rply, payload := readReply(t, conn)
	if rply != RplyReloadAllResult {
		t.Fatalf("expected RplyReloadAllResult, got %d", rply)
	}
	if len(payload) < 4 {
		t.Fatalf("short payload: %d bytes", len(payload))
	}
	ok := binary.LittleEndian.Uint16(payload[0:2])
	failed := binary.LittleEndian.Uint16(payload[2:4])
	if ok != 0 || failed != 0 {
		t.Errorf("expected 0/0, got ok=%d failed=%d", ok, failed)
	}
}

func TestReloadAllMultiple(t *testing.T) {
	// Three loaded services, one stopped + one started + one in transitional
	// state (we can't easily force STARTING in a unit test, so we cover
	// stopped+started which is the common case). All succeed.
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svcDir := t.TempDir()
	loader := config.NewDirLoader(server.services, []string{svcDir})
	server.services.SetLoader(loader)

	for _, name := range []string{"alpha", "beta", "gamma"} {
		if err := os.WriteFile(filepath.Join(svcDir, name), []byte("type = internal\n"), 0644); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
		if _, err := loader.LoadService(name); err != nil {
			t.Fatalf("load %s: %v", name, err)
		}
	}
	server.services.StartService(server.services.FindService("beta", false))
	if server.services.FindService("beta", false).State() != service.StateStarted {
		t.Fatal("beta should be STARTED")
	}

	// Modify all three on disk so reload has something to pick up.
	for _, name := range []string{"alpha", "beta", "gamma"} {
		if err := os.WriteFile(filepath.Join(svcDir, name), []byte("type = internal\nrestart = true\n"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()

	if err := WritePacket(conn, CmdReloadAll, nil); err != nil {
		t.Fatal(err)
	}
	rply, payload := readReply(t, conn)
	if rply != RplyReloadAllResult {
		t.Fatalf("expected RplyReloadAllResult, got %d", rply)
	}
	ok := binary.LittleEndian.Uint16(payload[0:2])
	failed := binary.LittleEndian.Uint16(payload[2:4])
	if ok != 3 || failed != 0 {
		t.Errorf("expected 3/0, got ok=%d failed=%d", ok, failed)
	}
}

func TestReloadAllPartialFailure(t *testing.T) {
	// Two services loaded; delete one's file from disk before reload-all.
	// The deleted one fails (loader cannot read it), the surviving one
	// succeeds.
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	var logged bytes.Buffer
	server.logger.SetOutput(&logged)

	svcDir := t.TempDir()
	loader := config.NewDirLoader(server.services, []string{svcDir})
	server.services.SetLoader(loader)

	for _, name := range []string{"keep", "doomed"} {
		if err := os.WriteFile(filepath.Join(svcDir, name), []byte("type = internal\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := loader.LoadService(name); err != nil {
			t.Fatalf("load %s: %v", name, err)
		}
	}

	if err := os.Remove(filepath.Join(svcDir, "doomed")); err != nil {
		t.Fatal(err)
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()

	if err := WritePacket(conn, CmdReloadAll, nil); err != nil {
		t.Fatal(err)
	}
	rply, payload := readReply(t, conn)
	if rply != RplyReloadAllResult {
		t.Fatalf("expected RplyReloadAllResult, got %d", rply)
	}
	ok := binary.LittleEndian.Uint16(payload[0:2])
	failed := binary.LittleEndian.Uint16(payload[2:4])
	if ok != 1 || failed != 1 {
		t.Errorf("expected 1 ok / 1 failed, got ok=%d failed=%d", ok, failed)
	}
	// "failed (see daemon log)", the client says.
	server.logger.SetOutput(io.Discard) // and no more to logged
	if !strings.Contains(logged.String(), "'doomed': not reloaded: ") || strings.Contains(logged.String(), "'keep'") {
		t.Errorf("the log says %q, want the service that failed", logged.String())
	}
}

// A reload through a handle whose service has been unloaded meanwhile (an
// unload that won the race against this client's find, or a reload-all
// working from its snapshot) must not put the name back. With a type
// change, the reload used to ReplaceService the detached object, and the
// set held the name again, as a record no dependent was linked to.
func TestReloadDoesNotResurrectUnloaded(t *testing.T) {
	server, sockPath := setupTestServer(t)
	defer server.Stop()

	svcDir := t.TempDir()
	loader := config.NewDirLoader(server.services, []string{svcDir})
	server.services.SetLoader(loader)
	path := filepath.Join(svcDir, "gone-svc")
	if err := os.WriteFile(path, []byte("type = internal\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := loader.LoadService("gone-svc"); err != nil {
		t.Fatalf("load failed: %v", err)
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()
	handle := findHandle(t, conn, "gone-svc")

	// The unload that won the race: past the gate, the handle still out.
	svc := server.services.FindService("gone-svc", false)
	server.services.UnloadService(svc)

	if err := os.WriteFile(path, []byte("type = process\ncommand = /bin/true\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := WritePacket(conn, CmdReloadService, EncodeHandle(handle)); err != nil {
		t.Fatal(err)
	}
	if r, _ := readReply(t, conn); r != RplyNAK {
		t.Errorf("reload of an unloaded service: rply=%d, want NAK", r)
	}
	if got := server.services.FindService("gone-svc", true); got != nil {
		t.Errorf("reload brought the unloaded service back as %T", got)
	}
}

// A service in transition is asked again; one that stays in it is counted
// apart from the failures, and named in the log. It was skipped without a word.
func TestReloadAllBusyService(t *testing.T) {
	for _, c := range []struct {
		patience         time.Duration
		ok, failed, busy uint16
	}{
		{time.Hour, 2, 0, 0},
		{0, 1, 0, 1},
	} {
		old := reloadAllPatience
		reloadAllPatience = c.patience
		t.Cleanup(func() { reloadAllPatience = old })
		server, sockPath := setupTestServer(t)
		defer server.Stop()
		var logged bytes.Buffer
		server.logger.SetLevel(logging.LevelWarn)
		server.logger.SetOutput(&logged)
		svcDir := t.TempDir()
		loader := config.NewDirLoader(server.services, []string{svcDir})
		server.services.SetLoader(loader)
		for name, body := range map[string]string{"dep": "", "starting": "depends-on: dep\n"} {
			if err := os.WriteFile(filepath.Join(svcDir, name), []byte("type = internal\n"+body), 0644); err != nil {
				t.Fatal(err)
			}
		}
		svc, err := loader.LoadService("starting")
		if err != nil {
			t.Fatal(err)
		}
		// STARTING until the queues are processed, as reload-all does
		// between two passes.
		server.services.WithGraphLock(svc.Start)
		if svc.State() != service.StateStarting {
			t.Fatalf("expected STARTING, got %v", svc.State())
		}

		conn := connectTest(t, sockPath)
		defer conn.Close()
		if err := WritePacket(conn, CmdReloadAll, nil); err != nil {
			t.Fatal(err)
		}
		rply, p := readReply(t, conn)
		if rply != RplyReloadAllResult || len(p) != 6 {
			t.Fatalf("reply %d %v", rply, p)
		}
		server.logger.SetOutput(io.Discard)
		n := func(i int) uint16 { return binary.LittleEndian.Uint16(p[i:]) }
		if n(0) != c.ok || n(2) != c.failed || n(4) != c.busy {
			t.Errorf("patience %v: ok %d, failed %d, busy %d; want %d, %d, %d", c.patience, n(0), n(2), n(4), c.ok, c.failed, c.busy)
		}
		if got := strings.Contains(logged.String(), "'starting': not reloaded: "); got != (c.busy > 0) {
			t.Errorf("patience %v: the log says %q", c.patience, logged.String())
		}
	}
}

// A STARTED service with a hook running, here the env-generator of a smooth
// recovery, is busy too. It was a failure.
func TestReloadAllRunningHook(t *testing.T) {
	old := reloadAllPatience
	defer func() { reloadAllPatience = old }()
	server, sockPath := setupTestServer(t)
	defer server.Stop()
	server.logger.SetOutput(io.Discard)
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(path(name), []byte(text), 0755); err != nil {
			t.Fatal(err)
		}
	}
	write("gen", "#!/bin/sh\necho >> "+path("runs")+"\nwhile [ -e "+path("hold")+" ]; do sleep 0.05; done\n")
	svcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(svcDir, "hooked"), []byte("type = process\ncommand = /bin/sleep 600\n"+
		"smooth-recovery = yes\nhook-timeout = 60\nenv-generator = "+path("gen")+"\n"), 0644); err != nil {
		t.Fatal(err)
	}
	loader := config.NewDirLoader(server.services, []string{svcDir})
	server.services.SetLoader(loader)
	svc, err := loader.LoadService("hooked")
	if err != nil {
		t.Fatal(err)
	}
	waitFor := func(what string, done func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !done(); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no %s", what)
			}
		}
	}
	server.services.StartService(svc)
	defer func() {
		os.Remove(path("hold"))
		server.services.StopService(svc)
		waitFor("stop", func() bool { return svc.State() == service.StateStopped })
	}()
	waitFor("start", func() bool { return svc.State() == service.StateStarted && svc.PID() > 0 })
	write("hold", "")
	if err := syscall.Kill(svc.PID(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor("env-generator", func() bool { b, _ := os.ReadFile(path("runs")); return len(b) == 2 })
	if svc.State() != service.StateStarted {
		t.Fatalf("%v during the smooth recovery, want STARTED", svc.State())
	}

	conn := connectTest(t, sockPath)
	defer conn.Close()
	for _, c := range []struct {
		patience time.Duration
		want     []byte // ok, failed, busy
	}{
		{0, []byte{0, 0, 0, 0, 1, 0}},
		{time.Hour, []byte{1, 0, 0, 0, 0, 0}},
	} {
		reloadAllPatience = c.patience
		if err := WritePacket(conn, CmdReloadAll, nil); err != nil {
			t.Fatal(err)
		}
		if c.patience > 0 {
			// Others are served, and may change services, meanwhile.
			other := connectTest(t, sockPath)
			defer other.Close()
			_ = other.SetDeadline(time.Now().Add(10 * time.Second))
			if err := WritePacket(other, CmdListServices, nil); err != nil {
				t.Fatal(err)
			}
			if rply, _ := readReply(t, other); rply != RplySvcInfo {
				t.Fatalf("list during the wait: reply %d", rply)
			}
			server.services.WithGraphLock(func() {})
			os.Remove(path("hold"))
		}
		if rply, p := readReply(t, conn); rply != RplyReloadAllResult || !bytes.Equal(p, c.want) {
			t.Errorf("patience %v: reply %d %v, want %v", c.patience, rply, p, c.want)
		}
	}
}

type countingLoader struct {
	*config.DirLoader
	reloads chan string
}

func (l countingLoader) ReloadService(svc service.Service) (service.Service, error) {
	defer func() { l.reloads <- svc.Name() }()
	return l.DirLoader.ReloadService(svc)
}

// Stop waits for the connections: a reload-all that waits for a service to
// settle does not hold it up.
func TestReloadAllEndsWithTheServer(t *testing.T) {
	old := reloadAllPatience
	reloadAllPatience = time.Hour
	defer func() { reloadAllPatience = old }()
	server, sockPath := setupTestServer(t)
	server.logger.SetOutput(io.Discard)
	svcDir := t.TempDir()
	loader := countingLoader{config.NewDirLoader(server.services, []string{svcDir}), make(chan string, 1)}
	server.services.SetLoader(loader)
	for name, body := range map[string]string{"idle": "type = internal\n", "starting": "type = scripted\ncommand = /bin/sleep 600\n"} {
		if err := os.WriteFile(filepath.Join(svcDir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := loader.LoadService(name); err != nil {
			t.Fatal(err)
		}
	}
	svc := server.services.FindService("starting", false)
	server.services.StartService(svc)
	if svc.State() != service.StateStarting || svc.PID() <= 0 {
		t.Fatalf("%v, pid %d; want it STARTING", svc.State(), svc.PID())
	}
	pid := svc.PID()

	conn := connectTest(t, sockPath)
	defer conn.Close()
	if err := WritePacket(conn, CmdReloadAll, nil); err != nil {
		t.Fatal(err)
	}
	<-loader.reloads // in its first pass
	stopped := make(chan struct{})
	go func() { server.Stop(); close(stopped) }()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Error("Stop waits for the reload-all")
	}
	_ = syscall.Kill(pid, syscall.SIGKILL) // ends the wait in any case
	<-stopped
	for end := time.Now().Add(10 * time.Second); svc.State() == service.StateStarting && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
}
