package main

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

// privateBus starts a dbus-daemon of its own on a socket in a temporary
// directory and returns its address and process.
func privateBus(t *testing.T) (string, *os.Process) {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("no dbus-daemon")
	}
	dir := t.TempDir()
	sock := filepath.Join(dir, "bus")
	conf := filepath.Join(dir, "bus.conf")
	if err := os.WriteFile(conf, []byte(`<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>custom</type>
  <listen>unix:path=`+sock+`</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--config-file="+conf, "--nofork", "--nopidfile")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGCONT)
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	for i := 0; i < 200; i++ {
		if busListens(sock) {
			return "unix:path=" + sock, cmd.Process
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("dbus-daemon did not listen")
	return "", nil
}

// busListens says whether a connection to the socket is taken. The
// socket's file is no sign of it: the file is there from bind(), and
// until listen() a connection is refused. A test that went by the file
// failed now and then with "connect: connection refused".
func busListens(sock string) bool {
	c, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return false
	}
	c.Close()
	return true
}

// A socket that is bound and not yet listened on has its file, and is
// not ready: the window in which the tests' own bus was dialled.
func TestBusListensNeedsMoreThanTheFile(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "bus")
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: sock}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("a bound socket has no file: %v", err)
	}
	if busListens(sock) {
		t.Error("a socket that is bound and not listened on counts as ready")
	}
	if err := unix.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}
	if !busListens(sock) {
		t.Error("a listening socket does not count as ready")
	}
}

func busConnect(t *testing.T, addr string, opts ...dbus.ConnOption) *dbus.Conn {
	t.Helper()
	c, err := dbus.Dial(addr, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Auth(nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Hello(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// vlTryCall is one Varlink call that gives up after d instead of hanging
// the test: ok is false when no reply came in time.
func vlTryCall(c net.Conn, br *bufio.Reader, d time.Duration, method string, params any) (map[string]any, string, bool) {
	b, _ := json.Marshal(map[string]any{"method": method, "parameters": params})
	_ = c.SetDeadline(time.Now().Add(d))
	if _, err := c.Write(append(b, 0)); err != nil {
		return nil, "", false
	}
	raw, err := br.ReadBytes(0)
	if err != nil {
		return nil, "", false
	}
	var out map[string]any
	if json.Unmarshal(raw[:len(raw)-1], &out) != nil {
		return nil, "", false
	}
	p, _ := out["parameters"].(map[string]any)
	e, _ := out["error"].(string)
	return p, e, true
}

// stuckWriters is the stacks of the goroutines blocked writing to the bus.
func stuckWriters() string {
	buf := make([]byte, 1<<22)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "sendAndIfClosed") {
			out = append(out, g)
		}
	}
	return strings.Join(out, "\n\n")
}

// sockOutq is what the kernel still holds unsent on the bus socket of c.
func sockOutq(c *dbus.Conn) int {
	// Not reachable through godbus; read every unix socket's queue of
	// this process instead and report the largest.
	ents, _ := os.ReadDir("/proc/self/fd")
	best := 0
	for _, e := range ents {
		var fd int
		if _, err := fmt.Sscanf(e.Name(), "%d", &fd); err != nil {
			continue
		}
		if n, err := unix.IoctlGetInt(fd, unix.SIOCOUTQ); err == nil && n > best {
			best = n
		}
	}
	return best
}

// With the bus daemon stopped, slinit-logind's writes to it pile up in the
// socket until the kernel's buffer is full. The signals were written from
// inside sessionMu, so the first one that no longer fit held the lock for
// as long as the bus daemon stayed stopped, and every session operation,
// the Varlink ones that do not need the bus among them, waited with it.
func TestBusStalledVarlinkKeepsAnswering(t *testing.T) {
	if !inMountNS(t) {
		return
	}
	m := nsLogind(t)
	addr, daemon := privateBus(t)

	var mu sync.Mutex
	count := map[string]int{}
	bytes := map[string]int{}
	m.conn = busConnect(t, addr, dbus.WithOutgoingInterceptor(func(msg *dbus.Message) {
		if msg.Type != dbus.TypeSignal {
			return
		}
		var b strings.Builder
		_ = msg.EncodeTo(&b, binary.LittleEndian)
		name := fmt.Sprint(msg.Headers[dbus.FieldMember].Value())
		mu.Lock()
		count[name]++
		bytes[name] += b.Len()
		mu.Unlock()
	}))

	// A subscriber, to see the signals arrive once the daemon runs again.
	watch := busConnect(t, addr)
	if err := watch.AddMatchSignal(dbus.WithMatchInterface(iface), dbus.WithMatchMember("SessionNew")); err != nil {
		t.Fatal(err)
	}
	sigs := make(chan *dbus.Signal, 1<<16)
	watch.Signal(sigs)

	path := vlServe(t, m)
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	br := bufio.NewReader(c)

	var current atomic.Value
	current.Store("")
	orig := varlinkPeerSession
	varlinkPeerSession = func(uint32, uint32) string { return current.Load().(string) }
	t.Cleanup(func() { varlinkPeerSession = orig })

	if err := daemon.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	const rounds = 600
	done := 0
	stuck := ""
	start := time.Now()
	for i := 0; i < rounds; i++ {
		leader := exec.Command("sleep", "60")
		if err := leader.Start(); err != nil {
			t.Fatal(err)
		}
		p, e, ok := vlTryCall(c, br, 3*time.Second, "io.systemd.Login.CreateSession", map[string]any{
			"UID": 0, "PID": map[string]any{"pid": leader.Process.Pid}, "Service": "login",
			"Type": "tty", "Class": "user",
		})
		if !ok || e != "" {
			_ = leader.Process.Kill()
			_ = leader.Wait()
			stuck = fmt.Sprintf("CreateSession %d: ok=%v error=%q", i, ok, e)
			break
		}
		id, _ := p["Id"].(string)
		current.Store(id)
		_, e, ok = vlTryCall(c, br, 3*time.Second, "io.systemd.Login.ReleaseSession", map[string]any{"Id": id})
		_ = leader.Process.Kill()
		_ = leader.Wait()
		if !ok || e != "" {
			stuck = fmt.Sprintf("ReleaseSession %d: ok=%v error=%q", i, ok, e)
			break
		}
		done++
	}
	elapsed := time.Since(start)
	mu.Lock()
	names := make([]string, 0, len(count))
	for n := range count {
		names = append(names, n)
	}
	sort.Strings(names)
	var lines []string
	for _, n := range names {
		lines = append(lines, fmt.Sprintf("%s: %d signals, %d bytes", n, count[n], bytes[n]))
	}
	mu.Unlock()
	t.Logf("bus daemon stopped: %d/%d create+release rounds in %v; outq %d bytes; dropped %d\n%s",
		done, rounds, elapsed, sockOutq(m.conn), m.droppedSignals(), strings.Join(lines, "\n"))
	if stuck == "" && m.droppedSignals() == 0 {
		t.Errorf("the bus's buffer and the queue never filled: the test proves nothing")
	}
	if stuck != "" {
		t.Errorf("with the bus daemon stopped, %s: no answer\n%s", stuck, stuckWriters())
		// Let the daemon go so the stuck write and the test can end.
		_ = daemon.Signal(syscall.SIGCONT)
		return
	}

	// Running again, the signals flow: the ones queued, and new ones.
	// A signal emitted while the queue is still full is dropped, by
	// design; so the new session is made once the backlog has gone out
	// (slow on one CPU under the race detector, where making it at once
	// lost its SessionNew).
	_ = daemon.Signal(syscall.SIGCONT)
	for drain := time.Now().Add(30 * time.Second); len(m.signals().q) > 0; {
		if time.Now().After(drain) {
			t.Fatalf("the queue did not drain after SIGCONT: %d left", len(m.signals().q))
		}
		time.Sleep(20 * time.Millisecond)
	}
	droppedBefore := m.droppedSignals()
	leader := nsLeader(t)
	p, e, ok := vlTryCall(c, br, 5*time.Second, "io.systemd.Login.CreateSession", map[string]any{
		"UID": 0, "PID": map[string]any{"pid": leader}, "Service": "login", "Type": "tty", "Class": "user",
	})
	if !ok || e != "" {
		t.Fatalf("CreateSession after SIGCONT: ok=%v %q", ok, e)
	}
	last, _ := p["Id"].(string)
	got := 0
	deadline := time.After(10 * time.Second)
	for {
		select {
		case s := <-sigs:
			if s.Name != iface+".SessionNew" {
				continue
			}
			got++
			if len(s.Body) > 0 && s.Body[0] == last {
				t.Logf("after SIGCONT: %d SessionNew delivered, %d dropped in all", got, m.droppedSignals())
				return
			}
		case <-deadline:
			t.Fatalf("SessionNew for %s not delivered after SIGCONT (%d others were; %d dropped since the queue drained)",
				last, got, m.droppedSignals()-droppedBefore)
		}
	}
}
