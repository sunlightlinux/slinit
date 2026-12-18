package control

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

func TestReadOnlySocketPath(t *testing.T) {
	for in, want := range map[string]string{
		"/run/slinit.socket": "/run/slinit-ro.socket",
		"/tmp/ctl":           "/tmp/ctl.ro",
	} {
		if got := ReadOnlySocketPath(in); got != want {
			t.Errorf("ReadOnlySocketPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func setupROServer(t *testing.T) (*Server, *service.ServiceSet, string) {
	t.Helper()
	return setupROServerB(t)
}

func setupROServerB(t testing.TB) (*Server, *service.ServiceSet, string) {
	t.Helper()
	dir := t.TempDir()
	sock := filepath.Join(dir, "ctl.socket")
	ss := service.NewServiceSet(&testLogger{})
	s := NewServer(ss, sock, logging.New(logging.LevelError))
	s.ROSockPath = ReadOnlySocketPath(sock)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Stop() })
	return s, ss, s.ROSockPath
}

// A user reads the boot report, without the PIDs.
func TestReadOnlySocketBootTime(t *testing.T) {
	_, ss, ro := setupROServer(t)

	fi, err := os.Stat(ro)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o666 || fi.Mode()&os.ModeSocket == 0 {
		t.Errorf("read-only socket mode %v, want a 0666 socket", fi.Mode())
	}

	svc := service.NewProcessService(ss, "sleeper")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	ss.AddService(svc)
	ss.StartService(svc)
	deadline := time.Now().Add(3 * time.Second)
	for svc.State() != service.StateStarted && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if svc.PID() <= 0 {
		t.Fatalf("sleeper not running (state %v)", svc.State())
	}
	t.Cleanup(func() { ss.StopService(svc) })

	conn := connectTest(t, ro)
	defer conn.Close()
	if err := WritePacket(conn, CmdQueryVersion, nil); err != nil {
		t.Fatal(err)
	}
	if rply, _ := readReply(t, conn); rply != RplyCPVersion {
		t.Fatalf("version reply %d, want RplyCPVersion", rply)
	}
	if err := WritePacket(conn, CmdBootTime, nil); err != nil {
		t.Fatal(err)
	}
	rply, payload := readReply(t, conn)
	if rply != RplyBootTime {
		t.Fatalf("boot-time reply %d, want RplyBootTime", rply)
	}
	info, err := DecodeBootTime(payload)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range info.Services {
		if e.Name == "sleeper" {
			found = true
			if e.PID != 0 {
				t.Errorf("read-only reply carries PID %d", e.PID)
			}
			if e.StartupNs <= 0 {
				t.Errorf("startup time missing: %d", e.StartupNs)
			}
		}
	}
	if !found {
		t.Error("sleeper missing from the read-only boot report")
	}
}

// Nothing outside the read-only list is served: the reply is BadReq,
// the connection ends, and no hook runs.
func TestReadOnlySocketRefusesOtherCommands(t *testing.T) {
	s, _, ro := setupROServer(t)
	called := make(chan struct{}, 1)
	s.ShutdownFunc = func(service.ShutdownType, uint8) { called <- struct{}{} }

	for _, cmd := range []uint8{CmdShutdown, CmdLoadService, CmdStartService, CmdSetEnv,
		CmdCatLog, CmdGetAllEnv, CmdServiceShow, CmdJournalQuery, CmdServiceStatus, CmdQueryServiceDscDir} {
		conn := connectTest(t, ro)
		if err := WritePacket(conn, cmd, []byte{byte(service.ShutdownPoweroff)}); err != nil {
			t.Fatal(err)
		}
		conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		rply, _, err := ReadPacket(conn)
		if err != nil || rply != RplyBadReq {
			t.Errorf("cmd %d: reply %d err %v, want RplyBadReq", cmd, rply, err)
		}
		if _, _, err := ReadPacket(conn); err == nil {
			t.Errorf("cmd %d: connection still open after a refused command", cmd)
		}
		conn.Close()
	}
	select {
	case <-called:
		t.Fatal("shutdown reached the read-only socket's server")
	default:
	}
}

// PID 1 serves the socket to everyone: connections are capped and each
// one ends on its own.
func TestReadOnlySocketBounded(t *testing.T) {
	orig, origUID := roConnLifetime, roMaxPerUID
	roConnLifetime = 300 * time.Millisecond
	roMaxPerUID = roMaxConns // the whole cap, from one test uid
	t.Cleanup(func() { roConnLifetime, roMaxPerUID = orig, origUID })
	_, _, ro := setupROServer(t)

	var held []net.Conn
	for i := 0; i < roMaxConns; i++ {
		c := connectTest(t, ro)
		held = append(held, c)
		// One round trip makes sure the server has taken the slot.
		if err := WritePacket(c, CmdQueryVersion, nil); err != nil {
			t.Fatal(err)
		}
		if rply, _ := readReply(t, c); rply != RplyCPVersion {
			t.Fatalf("conn %d: reply %d", i, rply)
		}
	}
	extra := connectTest(t, ro)
	extra.SetReadDeadline(time.Now().Add(2 * time.Second))
	WritePacket(extra, CmdQueryVersion, nil)
	if _, _, err := ReadPacket(extra); err == nil {
		t.Error("a connection past the cap was served")
	}
	extra.Close()

	// The held ones end at their lifetime, freeing the slots.
	for _, c := range held {
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, _, err := ReadPacket(c); err == nil {
			t.Error("read-only connection outlived its lifetime")
		}
		c.Close()
	}
	var ok bool
	for i := 0; i < 50 && !ok; i++ {
		c := connectTest(t, ro)
		c.SetReadDeadline(time.Now().Add(time.Second))
		WritePacket(c, CmdQueryVersion, nil)
		rply, _, err := ReadPacket(c)
		ok = err == nil && rply == RplyCPVersion
		c.Close()
		if !ok {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !ok {
		t.Error("slots not freed after the connections ended")
	}
}

// Stop removes the read-only socket too.
func TestReadOnlySocketStop(t *testing.T) {
	s, _, ro := setupROServer(t)
	c := connectTest(t, ro)
	defer c.Close()
	done := make(chan struct{})
	go func() { s.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop waited on an idle read-only connection")
	}
	if _, err := os.Lstat(ro); !os.IsNotExist(err) {
		t.Errorf("read-only socket left behind: %v", err)
	}
}

// A user lists the system's services (slinitctl --system list), with no
// PID in either list form.
func TestReadOnlySocketListsServices(t *testing.T) {
	_, ss, ro := setupROServer(t)
	svc := service.NewProcessService(ss, "sleeper")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	ss.AddService(svc)
	ss.StartService(svc)
	deadline := time.Now().Add(3 * time.Second)
	for svc.State() != service.StateStarted && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if svc.PID() <= 0 {
		t.Fatalf("sleeper not running (state %v)", svc.State())
	}
	t.Cleanup(func() { ss.StopService(svc) })

	conn := connectTest(t, ro)
	defer conn.Close()
	for _, cmd := range []uint8{CmdListServices, CmdListServices5, CmdListServices} {
		if err := WritePacket(conn, cmd, nil); err != nil {
			t.Fatal(err)
		}
		seen := false
		for {
			rply, payload := readReply(t, conn)
			if rply == RplyListDone {
				break
			}
			if rply != RplySvcInfo {
				t.Fatalf("cmd %d: reply %d", cmd, rply)
			}
			if cmd == CmdListServices {
				e, _, err := DecodeSvcInfo(payload)
				if err != nil {
					t.Fatal(err)
				}
				if e.Name == "sleeper" {
					seen = true
					if e.State != service.StateStarted || e.PID != 0 {
						t.Errorf("sleeper: state %v pid %d, want STARTED and no pid", e.State, e.PID)
					}
				}
			} else {
				e, _, err := DecodeSvcInfo5(payload)
				if err != nil {
					t.Fatal(err)
				}
				if e.Name == "sleeper" {
					seen = true
					if e.Status.State != service.StateStarted {
						t.Errorf("sleeper (list5): state %v", e.Status.State)
					}
				}
			}
		}
		if !seen {
			t.Errorf("cmd %d: sleeper not listed", cmd)
		}
	}
}

// One user holds at most roMaxPerUID connections: reconnecting in a loop
// cannot take every slot from the others.
func TestReadOnlySocketPerUserCap(t *testing.T) {
	_, _, ro := setupROServer(t)
	var held []net.Conn
	for i := 0; i < roMaxPerUID; i++ {
		c := connectTest(t, ro)
		held = append(held, c)
		WritePacket(c, CmdQueryVersion, nil)
		if rply, _ := readReply(t, c); rply != RplyCPVersion {
			t.Fatalf("conn %d: reply %d", i, rply)
		}
	}
	extra := connectTest(t, ro)
	extra.SetReadDeadline(time.Now().Add(2 * time.Second))
	WritePacket(extra, CmdQueryVersion, nil)
	if _, _, err := ReadPacket(extra); err == nil {
		t.Error("a connection past this user's share was served")
	}
	extra.Close()
	for _, c := range held {
		c.Close()
	}
}

// A connection answers at most roMaxRequests requests, then is closed:
// pipelined list requests cannot keep PID 1 encoding.
func TestReadOnlySocketRequestCap(t *testing.T) {
	_, _, ro := setupROServer(t)
	c := connectTest(t, ro)
	defer c.Close()
	for i := 0; i < roMaxRequests+1; i++ {
		WritePacket(c, CmdQueryVersion, nil)
	}
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	n := 0
	for {
		if _, _, err := ReadPacket(c); err != nil {
			break
		}
		n++
	}
	if n != roMaxRequests {
		t.Errorf("answered %d requests, want %d then closed", n, roMaxRequests)
	}
}

// A user's status NAME: a loaded service found (never loaded), its state
// without a PID, its description. A handle not given out is refused.
func TestReadOnlySocketStatusOfAService(t *testing.T) {
	_, ss, ro := setupROServer(t)
	svc := service.NewInternalService(ss, "web")
	svc.Record().SetDescription("The web server")
	ss.AddService(svc)
	ss.StartService(svc)

	conn := connectTest(t, ro)
	defer conn.Close()
	WritePacket(conn, CmdFindService, EncodeServiceName("not-loaded"))
	if rply, _ := readReply(t, conn); rply != RplyNoService {
		t.Fatalf("find of a service not loaded: reply %d", rply)
	}
	WritePacket(conn, CmdFindService, EncodeServiceName("web"))
	rply, payload := readReply(t, conn)
	if rply != RplyServiceRecord || len(payload) < 6 {
		t.Fatalf("find web: reply %d %v", rply, payload)
	}
	h := binary.LittleEndian.Uint32(payload[1:5])
	WritePacket(conn, CmdServiceStatus5, EncodeHandle(h))
	rply, payload = readReply(t, conn)
	if rply != RplyServiceStatus {
		t.Fatalf("status5: reply %d", rply)
	}
	if st, err := DecodeServiceStatus5(payload); err != nil || st.State != service.StateStarted {
		t.Errorf("status5: %+v %v", st, err)
	}
	WritePacket(conn, CmdQueryDescription, EncodeHandle(h))
	rply, payload = readReply(t, conn)
	if d, _, _ := DecodeServiceName(payload); rply != RplyDescription || d != "The web server" {
		t.Errorf("description: reply %d %q", rply, d)
	}
	WritePacket(conn, CmdServiceStatus5, EncodeHandle(h+5))
	if rply, _ := readReply(t, conn); rply != RplyBadReq {
		t.Errorf("a handle not given out: reply %d, want BadReq", rply)
	}
	if ss.FindService("not-loaded", false) != nil {
		t.Error("the read-only find loaded a service")
	}
}

// Every user can connect, and nothing sent as a descriptor is wanted.
func TestReadOnlySocketRefusesDescriptors(t *testing.T) {
	ln, err := listenUnixWorld(filepath.Join(t.TempDir(), "ro"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if refuses, supported := unixsock.RefusesFDs(ln.(*net.UnixListener)); supported && !refuses {
		t.Error("the read-only socket takes descriptors")
	}
}
