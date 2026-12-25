package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/dbustest"
	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// sessionCalls has the methods a stop waits for (answeredCalls), all of
// them the one function.
type sessionCalls func() (string, *dbus.Error)

func (f sessionCalls) CreateSession() (string, *dbus.Error)          { return f() }
func (f sessionCalls) CreateSessionWithPIDFD() (string, *dbus.Error) { return f() }
func (f sessionCalls) ReleaseSession() (string, *dbus.Error)         { return f() }

// stopServer is a server on a socket of the test's own, with a method
// t.T.Wait that says it was reached and returns when released.
type stopServer struct {
	*varlinkServer
	path             string
	reached, release chan struct{}
}

func newStopServer(t *testing.T, m *manager) *stopServer {
	t.Helper()
	s := &stopServer{newVarlinkServer(m), filepath.Join(t.TempDir(), "v"), make(chan struct{}, 8), make(chan struct{})}
	s.methods["t.T.Wait"] = func(*varlinkCall) (map[string]any, *varlinkError) {
		s.reached <- struct{}{}
		<-s.release
		return map[string]any{"done": true}, nil
	}
	if err := s.listen(s.path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.close)
	return s
}

func (s *stopServer) start() {
	s.wg.Add(1)
	go func() { defer s.wg.Done(); s.serve() }()
}

// waitStopping returns once stop has closed the server to new calls.
func (s *stopServer) waitStopping(t *testing.T) {
	t.Helper()
	waitUntil(t, 20*time.Second, "the server to stop reading", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.stopping
	})
}

const waitCall = `{"method":"t.T.Wait"}`

// A call that was read is answered before the daemon exits, and one that
// was not is refused in a way its sender can tell: ECONNRESET, where end
// of file would say that its answer was lost.
func TestStopAnswersWhatItHasRead(t *testing.T) {
	prev := varlinkStopWrite
	varlinkStopWrite = time.Nanosecond
	t.Cleanup(func() { varlinkStopWrite = prev })
	s := newStopServer(t, &manager{})
	s.start()
	v := vlDial(t, s.path)
	v.send(waitCall)
	<-s.reached
	v.send(waitCall) // stays in the socket behind the first

	stopped := make(chan bool, 1)
	go func() { stopped <- s.stop(time.Minute) }()
	s.waitStopping(t)
	select {
	case <-stopped:
		t.Error("the stop did not wait for the call in progress")
	case <-time.After(50 * time.Millisecond): // only a wrong one can be seen here
	}
	// The time to take an answer begins with the answer, not the stop.
	s.mu.Lock()
	varlinkStopWrite = time.Minute
	s.mu.Unlock()
	close(s.release)
	if out, err := v.recv(); err != nil || out["parameters"].(map[string]any)["done"] != true {
		t.Fatalf("answer %v, %v", out, err)
	}
	if _, err := v.recv(); !errors.Is(err, unix.ECONNRESET) {
		t.Errorf("the call not read ended with %v, want ECONNRESET", err)
	}
	if !<-stopped {
		t.Error("the stop says calls were left")
	}
	if len(s.reached) != 0 {
		t.Error("a call was read and carried out after the stop began")
	}
	if _, err := net.Dial("unix", s.path); err == nil {
		t.Error("the socket still takes connections")
	}
}

// Waiting in the listen queue, or accepted just as the daemon stops: not
// read either way.
func TestStopResetsWhatItHasNotRead(t *testing.T) {
	t.Run("in the queue", func(t *testing.T) {
		s := newStopServer(t, &manager{})
		v := vlDial(t, s.path) // nothing accepts
		v.send(waitCall)
		if !s.stop(time.Minute) {
			t.Error("the stop waited for a connection nobody accepted")
		}
		if _, err := v.recv(); !errors.Is(err, unix.ECONNRESET) {
			t.Errorf("%v, want ECONNRESET", err)
		}
	})
	t.Run("accepted", func(t *testing.T) {
		s := newStopServer(t, &manager{})
		v := vlDial(t, s.path)
		v.send(waitCall)
		c, err := s.l.AcceptUnix()
		if err != nil {
			t.Fatal(err)
		}
		s.stop(time.Minute)
		close(s.release)
		s.handle(c, &varlinkPeer{conn: c})
		c.Close()
		if _, err := v.recv(); !errors.Is(err, unix.ECONNRESET) {
			t.Errorf("%v, want ECONNRESET", err)
		}
		if len(s.reached) != 0 {
			t.Error("the call was carried out")
		}
	})
}

// A whole call that is in the reader's buffer behind the one in progress
// has been read: it is answered too.
func TestStopAnswersABufferedCall(t *testing.T) {
	s := newStopServer(t, &manager{})
	s.start()
	v := vlDial(t, s.path)
	v.send(waitCall + "\x00" + waitCall) // one write
	<-s.reached
	stopped := make(chan bool, 1)
	go func() { stopped <- s.stop(time.Minute) }()
	s.waitStopping(t)
	close(s.release)
	for range 2 {
		if _, err := v.recv(); err != nil {
			t.Fatalf("a call that was read has no answer: %v", err)
		}
	}
	if _, err := v.recv(); err != io.EOF {
		t.Errorf("then %v, want end of file", err)
	}
	if !<-stopped {
		t.Error("the stop says calls were left")
	}
}

// Nobody holds the stop for long: not an idle connection, not a client
// that does not read, and not a call that does not end.
func TestStopIsBounded(t *testing.T) {
	prevW, prevS := varlinkWriteTimeout, varlinkStopWrite
	varlinkWriteTimeout, varlinkStopWrite = time.Hour, 20*time.Millisecond
	t.Cleanup(func() { varlinkWriteTimeout, varlinkStopWrite = prevW, prevS })
	for _, deaf := range []string{"", `{"method":"t.T.Big"}`} {
		s := newStopServer(t, &manager{})
		s.methods["t.T.Big"] = func(*varlinkCall) (map[string]any, *varlinkError) {
			return map[string]any{"x": strings.Repeat("x", 8<<20)}, nil
		}
		s.start()
		v := vlDial(t, s.path)
		if deaf != "" {
			v.send(deaf)
			waitUntil(t, 20*time.Second, "the write to begin", func() bool {
				n, err := unixInq(v.c.(*net.UnixConn))
				return err != nil || n > 0
			})
		} else {
			v.call("org.varlink.service.GetInfo", nil) // it is being served
		}
		if !s.stop(20 * time.Second) {
			t.Errorf("a client that sent %q held the stop", deaf)
		}
	}
	s := newStopServer(t, &manager{})
	s.start()
	vlDial(t, s.path).send(waitCall)
	<-s.reached
	if s.stop(20 * time.Millisecond) {
		t.Error("the stop says a call in progress was answered")
	}
	close(s.release)
	s.wg.Wait()
}

// The socket another daemon has put in this one's place is its own.
func TestCloseLeavesAnotherDaemonsSocket(t *testing.T) {
	s := newStopServer(t, &manager{})
	prev := varlinkSocketPath
	varlinkSocketPath = s.path
	t.Cleanup(func() { varlinkSocketPath = prev })
	s.linkAliases(s.path)
	alias := filepath.Join(filepath.Dir(s.path), varlinkAliases[0])
	if err := os.Remove(s.path); err != nil {
		t.Fatal(err)
	}
	other, err := net.Listen("unix", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	s.close()
	for _, p := range []string{s.path, alias} {
		if c, err := net.Dial("unix", p); err != nil {
			t.Errorf("%s was taken from the other daemon: %v", filepath.Base(p), err)
		} else {
			c.Close()
		}
	}
	// Its own goes, with the alias, and once only.
	mine := newStopServer(t, &manager{})
	mine.linkAliases(mine.path)
	mine.close()
	for _, p := range []string{mine.path, filepath.Join(filepath.Dir(mine.path), varlinkAliases[0])} {
		if _, err := os.Lstat(p); !os.IsNotExist(err) {
			t.Errorf("%s was left: %v", filepath.Base(p), err)
		}
	}
	mine.close()
}

// The daemon's stop: calls over Varlink and D-Bus are answered, and the
// signals they cause are sent.
func TestDaemonStopInOrder(t *testing.T) {
	prevT, prevA := stopTotal, stopAnswers
	stopTotal, stopAnswers = 2*time.Minute, time.Minute
	t.Cleanup(func() { stopTotal, stopAnswers = prevT, prevA })
	out := &sink{}
	m := emitTestManager(t, out)
	m.conn.Close() // nobody there to answer the name's release
	s := newStopServer(t, m)
	s.start()
	release, releaseBus := make(chan struct{}), make(chan struct{})
	s.methods["t.T.Login"] = func(*varlinkCall) (map[string]any, *varlinkError) {
		s.reached <- struct{}{}
		<-release
		m.emit("/o", "t.T.New")
		return nil, nil
	}
	calls := answeredCalls()
	server, client := dbustest.Pair(t, calls.CloseReceivedFDs()...)
	if err := dbusservice.Export(server, sessionCalls(func() (string, *dbus.Error) {
		s.reached <- struct{}{}
		<-releaseBus
		m.emit("/o", "t.T.NewToo")
		return "c1", nil
	}), "/o", "t.T"); err != nil {
		t.Fatal(err)
	}
	v := vlDial(t, s.path)
	v.send(`{"method":"t.T.Login"}`)
	call := client.Object("t.T", "/o").Go("t.T.CreateSession", 0, nil)
	<-s.reached
	<-s.reached
	done := make(chan struct{})
	go func() { m.stop(s.varlinkServer, calls); close(done) }()
	s.waitStopping(t)
	close(release)
	if _, err := v.recv(); err != nil {
		t.Errorf("the Varlink call has no answer: %v", err)
	}
	select {
	case <-done:
		t.Error("the stop did not wait for the D-Bus call")
	case <-time.After(50 * time.Millisecond): // only a wrong one can be seen here
	}
	close(releaseBus)
	<-done
	_, quit := m.userMgrs.queue()
	select {
	case <-quit:
	default:
		t.Error("managers of lingering users are still started")
	}
	if got := strings.Join(out.sent(), " "); !strings.Contains(got, "t.T.New ") || !strings.Contains(got, "t.T.NewToo ") {
		t.Errorf("sent %q, want the signals of both calls", got)
	}
	if <-call.Done; call.Err != nil {
		t.Errorf("the D-Bus call has no answer: %v", call.Err)
	}
}

// A session made while the daemon stops is the next daemon's: in the
// records, its leader watched, its socket at the same path.
func TestSessionMadeDuringAStop(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	vl, err := m.startVarlink()
	if err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	create := vl.methods["io.systemd.Login.CreateSession"]
	vl.methods["io.systemd.Login.CreateSession"] = func(c *varlinkCall) (map[string]any, *varlinkError) {
		close(reached)
		<-release
		return create(c)
	}
	v := vlDial(t, varlinkSocketPath)
	v.send(`{"method":"io.systemd.Login.CreateSession","parameters":{"UID":0,"PID":{"pid":` + strconv.Itoa(int(nsLeader(t))) + `},"Service":"login","Type":"tty","Class":"user"}}`)
	<-reached
	stopped := make(chan bool, 1)
	go func() { stopped <- vl.stop(time.Minute) }()
	waitUntil(t, 20*time.Second, "the stop", func() bool { vl.mu.Lock(); defer vl.mu.Unlock(); return vl.stopping })
	close(release)
	out, err := v.recv()
	if err != nil {
		t.Fatal(err)
	}
	p, _ := out["parameters"].(map[string]any)
	id, _ := p["Id"].(string)
	if !<-stopped || id == "" {
		t.Fatalf("no session: %v", out)
	}
	m.stopLeaderWatch(id) // gone with the daemon

	next := &manager{inhibitors: newInhibitRegistry()}
	next.reapDeadSessions()
	t.Cleanup(func() { next.stopLeaderWatch(id) })
	if recs := loadSessionRecords(); len(recs) != 1 || recs[0].ID != id {
		t.Errorf("the next daemon finds %+v, want %s", recs, id)
	}
	nvl, err := next.startVarlink()
	if err != nil {
		t.Fatal(err)
	}
	vl.close() // the old one's, deferred, comes late
	if _, e := vlDial(t, varlinkSocketPath).call("org.varlink.service.GetInfo", nil); e != "" {
		t.Errorf("the next daemon's socket: %s", e)
	}
	if !nvl.stop(time.Minute) {
		t.Error("the next daemon does not stop")
	}
}

// With everything stuck at once, a call on each side, the bus and the
// connection's Close, the daemon is gone in time for pam_slinit, which
// gives a process that dropped its call three seconds to let go of the
// bus name.
func TestStopIsOverInTime(t *testing.T) {
	if stopTotal > 2*time.Second || stopAnswers+stopClose >= stopTotal {
		t.Fatalf("a stop may take %v, %v of it for calls: want two seconds at most, with some for the signals", stopTotal, stopAnswers)
	}
	var took time.Duration
	for range 3 { // a busy machine may be late once
		if took = stuckStop(t); took < 2800*time.Millisecond {
			return
		}
	}
	t.Errorf("the stop took %v", took)
}

func stuckStop(t *testing.T) time.Duration {
	calls := answeredCalls()
	conn, peer := dbustest.Peer(t, calls.CloseReceivedFDs()...)
	m := &manager{conn: conn}
	s := newStopServer(t, m)
	s.start()
	vlDial(t, s.path).send(waitCall)
	<-s.reached
	if err := dbusservice.Export(conn, sessionCalls(func() (string, *dbus.Error) {
		s.reached <- struct{}{}
		<-s.release
		return "", nil
	}), "/o", "t.T"); err != nil {
		t.Fatal(err)
	}
	call := &dbus.Message{Type: dbus.TypeMethodCall, Headers: map[dbus.HeaderField]dbus.Variant{
		dbus.FieldPath:      dbus.MakeVariant(dbus.ObjectPath("/o")),
		dbus.FieldInterface: dbus.MakeVariant("t.T"),
		dbus.FieldMember:    dbus.MakeVariant("CreateSession"),
	}}
	var raw bytes.Buffer
	if err := call.EncodeTo(&raw, binary.LittleEndian); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(raw.Bytes()[8:], 7)
	if _, err := peer.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	<-s.reached
	big := strings.Repeat("x", 8<<20) // more than the socket takes
	m.emit("/o", "t.T.S", big)
	waitUntil(t, 20*time.Second, "the write to begin", func() bool {
		n, err := unixInq(peer)
		return err != nil || n > 0
	})
	begin := time.Now()
	m.stop(s.varlinkServer, calls)
	took := time.Since(begin)
	close(s.release)
	peer.Close()
	s.wg.Wait()
	m.signals().close()
	return took
}

// The last signals still come from the name, for that is how a desktop
// subscribes to them, and the name is free when the stop is over.
func TestStopReleasesTheNameAfterTheSignals(t *testing.T) {
	addr := dbustest.PrivateBus(t)
	dial := func(o ...dbus.ConnOption) *dbus.Conn {
		c, err := dbus.Connect(addr, o...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	calls := answeredCalls()
	conn, client := dial(calls.CloseReceivedFDs()...), dial()
	if _, err := conn.RequestName(busName, 0); err != nil {
		t.Fatal(err)
	}
	if err := client.AddMatchSignal(dbus.WithMatchSender(busName)); err != nil {
		t.Fatal(err)
	}
	if err := client.AddMatchSignal(dbus.WithMatchSender("org.freedesktop.DBus"), dbus.WithMatchMember("NameOwnerChanged"), dbus.WithMatchArg(0, busName)); err != nil {
		t.Fatal(err)
	}
	ch := make(chan *dbus.Signal, 16)
	client.Signal(ch)
	m := &manager{conn: conn}
	s := newStopServer(t, m)
	s.start()
	// Kept open past the stop: what frees the name is the release.
	m.watchMu.Lock()
	m.emit("/o", "t.T.Last")
	m.stop(s.varlinkServer, calls)
	var got []string
	for timeout := time.After(20 * time.Second); len(got) < 2; {
		select {
		case sig := <-ch:
			got = append(got, sig.Name)
		case <-timeout:
			t.Fatalf("got %v, want the signal and then the release", got)
		}
	}
	if got[0] != "t.T.Last" || got[1] != "org.freedesktop.DBus.NameOwnerChanged" {
		t.Errorf("got %v, want the signal and then the release", got)
	}
	if !conn.Connected() {
		t.Error("the connection was closed: the test shows nothing about the release")
	}
	m.watchMu.Unlock()
}

// unixInq is how much waits to be read from c.
func unixInq(c *net.UnixConn) (n int, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	if cerr := raw.Control(func(fd uintptr) { n, err = unix.IoctlGetInt(int(fd), unix.TIOCINQ) }); cerr != nil {
		return 0, cerr
	}
	return n, err
}

// Calls the first wait gave up on get the rest of the time once the
// signals are out: the daemon has it, and their logins would fail.
func TestStopGivesLateCallsTheRest(t *testing.T) {
	prevT, prevA := stopTotal, stopAnswers
	stopTotal, stopAnswers = 2*time.Minute, time.Millisecond
	t.Cleanup(func() { stopTotal, stopAnswers = prevT, prevA })
	for _, late := range []string{"Varlink", "D-Bus"} {
		t.Run(late, func(t *testing.T) {
			m := emitTestManager(t, &sink{})
			m.conn.Close()
			s := newStopServer(t, m)
			s.start()
			calls := answeredCalls()
			server, client := dbustest.Pair(t, calls.CloseReceivedFDs()...)
			if err := dbusservice.Export(server, sessionCalls(func() (string, *dbus.Error) {
				s.reached <- struct{}{}
				<-s.release
				return "c1", nil
			}), "/o", "t.T"); err != nil {
				t.Fatal(err)
			}
			v := vlDial(t, s.path)
			var call *dbus.Call
			if late == "Varlink" {
				v.send(waitCall)
			} else {
				call = client.Object("t.T", "/o").Go("t.T.CreateSession", 0, nil)
			}
			<-s.reached
			done := make(chan struct{})
			go func() { m.stop(s.varlinkServer, calls); close(done) }()
			waitUntil(t, 20*time.Second, "the first wait to end", func() bool { return !m.signals().emit("/o", "t.T.X") })
			select {
			case <-done:
				t.Error("the stop did not wait again")
			case <-time.After(50 * time.Millisecond): // only a wrong one can be seen here
			}
			close(s.release)
			if call == nil {
				if _, err := v.recv(); err != nil {
					t.Errorf("no answer: %v", err)
				}
			} else if <-call.Done; call.Err != nil {
				t.Errorf("no answer: %v", call.Err)
			}
			<-done
		})
	}
}

// serveOn runs m's serve with its Varlink socket in a temporary directory,
// and returns the socket's path and where the exit status comes.
func serveOn(t *testing.T, m *manager, finish func() error) (string, chan int) {
	t.Helper()
	prev := varlinkSocketPath
	varlinkSocketPath = filepath.Join(t.TempDir(), "v")
	code := make(chan int, 1)
	ended := make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-ended:
		case <-time.After(5 * time.Second): // exitOf has said so
		}
		varlinkSocketPath = prev
	})
	go func() { defer close(ended); code <- m.serve(answeredCalls(), finish) }()
	return varlinkSocketPath, code
}

func exitOf(t *testing.T, code chan int) int {
	t.Helper()
	select {
	case c := <-code:
		return c
	case <-time.After(20 * time.Second):
		t.Fatal("the daemon does not exit")
		return -1
	}
}

// A SIGTERM while the daemon is still starting, its Varlink socket open
// already, is an orderly stop: not death on the spot, and not one that
// waits for a start held up by the bus.
func TestStopDuringTheStart(t *testing.T) {
	server, _ := dbustest.Pair(t)
	held := make(chan struct{})
	defer close(held)
	path, code := serveOn(t, &manager{conn: server}, func() error {
		// No handler, and this ends the test binary.
		if err := unix.Kill(os.Getpid(), unix.SIGTERM); err != nil {
			t.Error(err)
		}
		<-held
		return nil
	})
	if c := exitOf(t, code); c != 0 {
		t.Errorf("exit status %d", c)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Errorf("the socket was left: %v", err)
	}
}

// A start that fails ends the daemon with an error.
func TestServeAfterAFailedStart(t *testing.T) {
	server, _ := dbustest.Pair(t)
	_, code := serveOn(t, &manager{conn: server}, func() error { return errors.New("no name") })
	if c := exitOf(t, code); c != 1 {
		t.Errorf("exit status %d, want 1", c)
	}
}

// SIGHUPs that come faster than they are served do not cost the SIGTERM
// behind them.
func TestStopAfterABurstOfReloads(t *testing.T) {
	fakeConfRoot(t)
	server, _ := dbustest.Pair(t)
	m := &manager{conn: server, inhibitors: newInhibitRegistry()}
	m.buttons = loadButtonConfig()
	up := make(chan struct{})
	m.reloadMu.Lock() // the first reload is held up
	_, code := serveOn(t, m, func() error { close(up); return nil })
	<-up
	for _, sig := range []unix.Signal{unix.SIGHUP, unix.SIGHUP, unix.SIGHUP, unix.SIGHUP, unix.SIGTERM} {
		if err := unix.Kill(os.Getpid(), sig); err != nil {
			t.Error(err)
		}
		time.Sleep(20 * time.Millisecond) // the kernel and the runtime merge what comes at once
	}
	m.reloadMu.Unlock()
	if c := exitOf(t, code); c != 0 {
		t.Errorf("exit status %d", c)
	}
}

// When the bus is lost the daemon exits to be started again, but first
// answers the Varlink calls it has read.
func TestLostBusAnswersVarlink(t *testing.T) {
	orig := varlinkPeerPrivileged
	varlinkPeerPrivileged = func(*varlinkPeer) bool { return true }
	t.Cleanup(func() { varlinkPeerPrivileged = orig })
	m := usersBus(t)
	server, _ := dbustest.Pair(t)
	m.conn = server
	prev := stopTotal
	stopTotal = time.Minute
	t.Cleanup(func() { stopTotal = prev })
	up := make(chan struct{})
	path, code := serveOn(t, m, func() error { close(up); return nil })
	<-up
	v := vlDial(t, path)
	// Refused in the end (no SessionsMax here), once it has the lock.
	sessionMu.Lock()
	v.send(`{"method":"io.systemd.Login.CreateSession","parameters":{"UID":0,"PID":{"pid":` +
		strconv.Itoa(int(nsLeader(t))) + `},"Type":"tty","Class":"user"}}`)
	waitUntil(t, 20*time.Second, "the call to be read", func() bool {
		n, err := unixOutq(v.c.(*net.UnixConn))
		return err != nil || n == 0
	})
	server.Close()
	select {
	case c := <-code:
		code <- c
		t.Error("the daemon left with the call in progress")
	case <-time.After(50 * time.Millisecond): // only a wrong one can be seen here
	}
	sessionMu.Unlock()
	if out, err := v.recv(); err != nil || out["error"] == nil {
		t.Errorf("answer %v, %v; want a refusal", out, err)
	}
	if c := exitOf(t, code); c != 1 {
		t.Errorf("exit status %d, want 1", c)
	}
}

// Each method a login or logout hangs on is waited for, by the name the
// manager has it under.
func TestAnsweredCalls(t *testing.T) {
	for _, name := range []string{"CreateSession", "CreateSessionWithPIDFD", "ReleaseSession"} {
		if !reflect.ValueOf(&manager{}).MethodByName(name).IsValid() {
			t.Errorf("the manager has no method %s", name)
		}
		calls := answeredCalls()
		server, client := dbustest.Pair(t, calls.CloseReceivedFDs()...)
		reached, release := make(chan struct{}), make(chan struct{})
		if err := dbusservice.Export(server, sessionCalls(func() (string, *dbus.Error) {
			close(reached)
			<-release
			return "", nil
		}), "/o", "t.T"); err != nil {
			t.Fatal(err)
		}
		call := client.Object("t.T", "/o").Go("t.T."+name, 0, nil)
		<-reached
		if calls.Wait(0) {
			t.Errorf("a stop does not wait for %s", name)
		}
		close(release)
		<-call.Done
	}
}

// unixOutq is how much of what c sent has not been read.
func unixOutq(c *net.UnixConn) (n int, err error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	if cerr := raw.Control(func(fd uintptr) { n, err = unix.IoctlGetInt(int(fd), unix.TIOCOUTQ) }); cerr != nil {
		return 0, cerr
	}
	return n, err
}

// nameOwner asks the bus whether anybody has the daemon's name.
func nameOwned(t *testing.T, c *dbus.Conn) (has bool) {
	t.Helper()
	if err := c.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, busName).Store(&has); err != nil {
		t.Fatal(err)
	}
	return has
}

// stderrOf is what f writes to the standard error, a few lines at most.
func stderrOf(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	f()
	os.Stderr = orig
	w.Close()
	b, err := io.ReadAll(r)
	r.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A start still going on when the daemon stops takes no name any more,
// does not wait for the controllers, and says nothing about either.
func TestStoppedStartTakesNoName(t *testing.T) {
	addr := dbustest.PrivateBus(t)
	dial := func() *dbus.Conn {
		c, err := dbus.Connect(addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	m, other := &manager{conn: dial()}, dial()
	m.ending.begin()
	for _, adopted := range []chan struct{}{closedChan(), make(chan struct{})} {
		said := stderrOf(t, func() {
			if err := m.takeNames(adopted); err != nil {
				t.Errorf("takeNames: %v", err)
			}
		})
		if nameOwned(t, other) {
			t.Error("the name was taken after the stop had begun")
		}
		if said != "" {
			t.Errorf("said %q", said)
		}
	}
}

func closedChan() chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}

// A start that asked for the name just before the stop let go of it, and
// is given it just after, gives it back.
func TestNameWonTooLateIsGivenBack(t *testing.T) {
	addr := dbustest.PrivateBus(t)
	m := &manager{}
	asked := false
	conn, err := dbus.Connect(addr, dbus.WithOutgoingInterceptor(func(msg *dbus.Message) {
		if member, _ := msg.Headers[dbus.FieldMember].Value().(string); member == "RequestName" && !asked {
			// On its way out, not sent yet: the stop's release goes first.
			asked = true
			m.ending.begin()
			m.ending.release()
			if _, err := m.conn.ReleaseName(busName); err != nil {
				t.Error(err)
			}
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	other, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	m.conn = conn
	if err := m.takeNames(closedChan()); err != nil {
		t.Errorf("takeNames: %v", err)
	}
	if !asked {
		t.Error("the name was not asked for: the test shows nothing")
	}
	if nameOwned(t, other) {
		t.Error("the daemon has the name again after its stop released it")
	}
}

// The name of the systemd1 stand-in, asked for as the connection closes,
// is no failure to report.
func TestSystemd1NameOnAClosedBus(t *testing.T) {
	conn, _ := dbustest.Pair(t)
	conn.Close()
	if said := stderrOf(t, func() { registerSystemd1(conn, false, true) }); said != "" {
		t.Errorf("said %q", said)
	}
}

// Both ways for the daemon to end tell the start so before anything else.
func TestStopTellsTheStart(t *testing.T) {
	for _, how := range []string{"SIGTERM", "lost bus"} {
		server, _ := dbustest.Pair(t)
		m := &manager{conn: server}
		_, code := serveOn(t, m, func() error {
			if how == "SIGTERM" {
				if err := unix.Kill(os.Getpid(), unix.SIGTERM); err != nil {
					t.Error(err)
				}
			} else {
				server.Close()
			}
			return nil
		})
		exitOf(t, code)
		if !m.ending.begun() {
			t.Errorf("%s: the start was not told", how)
		}
	}
}

// The stop says that it lets go of the name before the bus can read so: a
// start that wins it in between would keep it otherwise.
func TestStopSaysItReleasesTheNameFirst(t *testing.T) {
	m := &manager{}
	asked, said := false, false
	conn, err := dbus.Connect(dbustest.PrivateBus(t), dbus.WithOutgoingInterceptor(func(msg *dbus.Message) {
		if member, _ := msg.Headers[dbus.FieldMember].Value().(string); member == "ReleaseName" {
			asked, said = true, m.ending.released()
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	m.conn = conn
	m.stop(nil, answeredCalls())
	if !asked {
		t.Error("the stop did not release the name")
	} else if !said {
		t.Error("the start was not told before the release")
	}
}
