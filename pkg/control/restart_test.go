package control

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"encoding/binary"

	"github.com/sunlightlinux/slinit/pkg/service"
)

type eventCounter struct {
	of service.ServiceEvent
	n  int
}

func (c *eventCounter) ServiceEvent(_ service.Service, e service.ServiceEvent) {
	if e == c.of {
		c.n++
	}
}

func restartWait(t *testing.T, svc service.Service, want service.ServiceState) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); svc.State() != want; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s is %v, want %v", svc.Name(), svc.State(), want)
		}
	}
}

// restartClient sends requests as slinitctl does, on one connection.
type restartClient struct {
	t    *testing.T
	conn net.Conn
}

func (c restartClient) send(cmd uint8, p []byte) (uint8, []byte) {
	c.t.Helper()
	if err := WritePacket(c.conn, cmd, p); err != nil {
		c.t.Fatal(err)
	}
	return readReply(c.t, c.conn)
}

func (c restartClient) handle(name string) uint32 {
	c.t.Helper()
	_, p := c.send(CmdFindService, EncodeServiceName(name))
	if len(p) < 5 {
		c.t.Fatalf("find %s: %v", name, p)
	}
	return binary.LittleEndian.Uint32(p[1:5])
}

// startTells sends the start half of a restart that is over, and wants the
// event that ended it again: slinitctl waits for one, and has thrown away
// what came before it asked.
func (c restartClient) startTells(h uint32, want service.ServiceEvent) {
	c.t.Helper()
	if err := WritePacket(c.conn, CmdStartService, EncodeHandle(h)); err != nil {
		c.t.Fatal(err)
	}
	_ = c.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer c.conn.SetReadDeadline(time.Time{})
	acked, told := false, false
	for !acked || !told {
		rply, p, err := ReadPacket(c.conn)
		if err != nil {
			c.t.Fatalf("start: ACK %v, event %v: %v", acked, told, err)
		}
		switch rply {
		case InfoServiceEvent5:
		case InfoServiceEvent:
			_, e, _, err := DecodeServiceEvent(p)
			if err != nil {
				c.t.Fatal(err)
			}
			told = told || service.ServiceEvent(e) == want
		case RplyACK:
			acked = true
		default:
			c.t.Fatalf("start: reply %d, want ACK", rply)
		}
	}
}

// A service that starts at once has started before its client asks for it.
func TestRestartOverBeforeTheStartIsAskedFor(t *testing.T) {
	server, sock := setupTestServer(t)
	defer server.Stop()
	s := service.NewInternalService(server.services, "s")
	server.services.AddService(s)
	server.services.StartService(s)
	conn := connectTest(t, sock)
	defer conn.Close()
	c := restartClient{t, conn}
	h := c.handle("s")
	if rply, _ := c.send(CmdStopService, append(EncodeHandle(h), StopFlagRestarting)); rply != RplyACK {
		t.Fatalf("stop: reply %d", rply)
	}
	restartWait(t, s, service.StateStarted)
	// No event of the restart itself may be left to be read for the one sent
	// again.
	_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	for {
		if _, _, err := ReadPacket(conn); err != nil {
			break
		}
	}
	c.startTells(h, service.EventStarted)
}

// The three ways a restart is asked for: slinitctl, which waits for the
// stop; the same with --no-wait; and the flag of dinit's restart.
var restartWays = []struct {
	name       string
	flag       uint8
	start      bool
	waitToStop bool
}{
	{"slinitctl", StopFlagRestarting, true, true},
	{"slinitctl --no-wait", StopFlagRestarting, true, false},
	{"restart flag", 0x04, false, false},
}

// A restart leaves alone the dependency that only the restarted service
// holds, brings its dependents back, and those down stay down.
func TestRestartKeepsDependenciesAndDependents(t *testing.T) {
	for _, way := range restartWays {
		t.Run(way.name, func(t *testing.T) {
			server, sock := setupTestServer(t)
			defer server.Stop()
			ss := server.services
			mk := func(name string, deps ...service.Service) service.Service {
				s := service.NewInternalService(ss, name)
				ss.AddService(s)
				for _, d := range deps {
					s.Record().AddDep(d, service.DepRegular)
				}
				return s
			}
			bus := mk("bus")
			app := mk("app", bus)
			theme := mk("theme")
			greeter := mk("greeter", app, theme)
			down := mk("down", app)
			top := service.NewInternalService(ss, "top")
			ss.AddService(top)
			top.Record().AddDep(app, service.DepWaitsFor)
			top.Record().AddDep(greeter, service.DepWaitsFor)
			ss.StartService(top)
			for _, s := range []service.Service{bus, app, theme, greeter, top} {
				restartWait(t, s, service.StateStarted)
			}
			count := func(s service.Service, e service.ServiceEvent) *eventCounter {
				c := &eventCounter{of: e}
				s.Record().AddListener(c)
				return c
			}
			busStops, themeStops := count(bus, service.EventStopped), count(theme, service.EventStopped)
			appStarts, greeterStarts := count(app, service.EventStarted), count(greeter, service.EventStarted)

			conn := connectTest(t, sock)
			defer conn.Close()
			c := restartClient{t, conn}
			h := c.handle("app")
			if rply, _ := c.send(CmdStopService, append(EncodeHandle(h), way.flag)); rply != RplyACK {
				t.Fatalf("stop: reply %d", rply)
			}
			if way.start {
				if rply, _ := c.send(CmdStartService, EncodeHandle(h)); rply != RplyACK {
					t.Fatalf("start: reply %d, want ACK", rply)
				}
			}
			restartWait(t, app, service.StateStarted)
			restartWait(t, greeter, service.StateStarted)
			ss.WithGraphLock(func() {
				if busStops.n != 0 || themeStops.n != 0 {
					t.Errorf("stopped: the dependency %d times, the dependent's %d", busStops.n, themeStops.n)
				}
				if appStarts.n != 1 || greeterStarts.n != 1 {
					t.Errorf("started: the service %d times, its dependent %d; want 1 each", appStarts.n, greeterStarts.n)
				}
			})
			if down.State() != service.StateStopped {
				t.Errorf("a dependent that was down is %v", down.State())
			}
			// What wanted them still does, and nothing else.
			ss.StopService(top)
			for _, s := range []service.Service{app, greeter, bus, theme} {
				restartWait(t, s, service.StateStopped)
			}
		})
	}
}

// restartProcess is a started process service that appends a line to the
// returned file at each start; script runs after that.
func restartProcess(t *testing.T, server *Server, script string, set func(*service.ProcessService)) (*service.ProcessService, func() int) {
	t.Helper()
	runs := filepath.Join(t.TempDir(), "runs")
	s := service.NewProcessService(server.services, "p")
	s.SetCommand([]string{"/bin/sh", "-c", "echo >> " + runs + "; " + script})
	if set != nil {
		set(s)
	}
	server.services.AddService(s)
	n := func() int {
		b, _ := os.ReadFile(runs)
		return strings.Count(string(b), "\n")
	}
	server.services.StartService(s)
	restartWait(t, s, service.StateStarted)
	for end := time.Now().Add(5 * time.Second); n() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("setup: the process did not run")
		}
	}
	t.Cleanup(func() { server.services.StopService(s); restartWait(t, s, service.StateStopped) })
	return s, n
}

// restart-delay is for automatic restarts.
func TestRestartAskedForHasNoDelay(t *testing.T) {
	for _, way := range restartWays {
		t.Run(way.name, func(t *testing.T) {
			server, sock := setupTestServer(t)
			defer server.Stop()
			p, runs := restartProcess(t, server, "exec sleep 100", func(s *service.ProcessService) {
				s.SetRestartDelay(time.Hour)
			})
			conn := connectTest(t, sock)
			defer conn.Close()
			c := restartClient{t, conn}
			h := c.handle("p")
			c.send(CmdStopService, append(EncodeHandle(h), way.flag))
			if way.start {
				c.send(CmdStartService, EncodeHandle(h))
			}
			for end := time.Now().Add(5 * time.Second); runs() != 2; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("%d runs, service %v", runs(), p.State())
				}
			}
			restartWait(t, p, service.StateStarted)
		})
	}
}

// A start that fails in a restart is not tried again by the client's
// start request, which says that it failed.
func TestRestartThatFailsIsNotTriedTwice(t *testing.T) {
	server, sock := setupTestServer(t)
	defer server.Stop()
	p, _ := restartProcess(t, server, "exec sleep 100", nil)
	failures := &eventCounter{of: service.EventFailedStart}
	server.services.WithGraphLock(func() {
		p.Record().AddListener(failures)
		p.SetCommand([]string{"/no/such/program"})
	})
	conn := connectTest(t, sock)
	defer conn.Close()
	c := restartClient{t, conn}
	h := c.handle("p")
	if rply, _ := c.send(CmdStopService, append(EncodeHandle(h), StopFlagRestarting)); rply != RplyACK {
		t.Fatalf("stop: reply %d", rply)
	}
	failed := func() (n int) {
		server.services.WithGraphLock(func() { n = failures.n })
		return n
	}
	for end := time.Now().Add(5 * time.Second); failed() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("no failed start; the service is %v", p.State())
		}
	}
	restartWait(t, p, service.StateStopped)
	c.startTells(h, service.EventFailedStart)
	if n := failed(); n != 1 {
		t.Errorf("%d failed starts, want 1", n)
	}
	// A later start is a new one.
	c.send(CmdStartService, EncodeHandle(h))
	for end := time.Now().Add(5 * time.Second); failed() != 2; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a later start was not made")
		}
	}
}

// A stop asked for by someone else in the middle of a restart wins over
// it; the client's start that follows is then a start.
func TestStopDuringARestart(t *testing.T) {
	server, sock := setupTestServer(t)
	defer server.Stop()
	p, runs := restartProcess(t, server, "trap 'sleep 0.3; exit 0' TERM; while :; do sleep 0.02; done", nil)
	time.Sleep(50 * time.Millisecond) // the trap
	conn := connectTest(t, sock)
	defer conn.Close()
	c := restartClient{t, conn}
	h := c.handle("p")
	c.send(CmdStopService, append(EncodeHandle(h), StopFlagRestarting))
	if st := p.State(); st != service.StateStopping {
		t.Fatalf("setup: %v, want STOPPING", st)
	}
	server.services.StopService(p)
	restartWait(t, p, service.StateStopped)
	time.Sleep(50 * time.Millisecond)
	if n := runs(); n != 1 || p.State() != service.StateStopped {
		t.Fatalf("%d runs, %v: started in spite of the stop", n, p.State())
	}
	if rply, _ := c.send(CmdStartService, EncodeHandle(h)); rply != RplyACK {
		t.Errorf("start: reply %d", rply)
	}
	restartWait(t, p, service.StateStarted)
}

// restart-mode = direct keeps dependents up over an automatic restart. One
// asked for restarts them.
func TestRestartAskedForWithDirectMode(t *testing.T) {
	server, sock := setupTestServer(t)
	defer server.Stop()
	ss := server.services
	app, dept := service.NewInternalService(ss, "app"), service.NewInternalService(ss, "dept")
	ss.AddService(app)
	ss.AddService(dept)
	app.Record().SetRestartMode(service.RestartModeDirect)
	dept.Record().AddDep(app, service.DepRegular)
	ss.StartService(dept)
	restartWait(t, dept, service.StateStarted)
	starts := &eventCounter{of: service.EventStarted}
	dept.Record().AddListener(starts)
	conn := connectTest(t, sock)
	defer conn.Close()
	c := restartClient{t, conn}
	h := c.handle("app")
	c.send(CmdStopService, append(EncodeHandle(h), StopFlagRestarting))
	c.send(CmdStartService, EncodeHandle(h))
	restartWait(t, app, service.StateStarted)
	restartWait(t, dept, service.StateStarted)
	ss.WithGraphLock(func() {
		if starts.n != 1 {
			t.Errorf("the dependent started %d times, want 1", starts.n)
		}
	})
}
