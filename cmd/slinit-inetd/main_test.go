package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestInheritedListenersRejectsMissingEnv(t *testing.T) {
	t.Setenv("LISTEN_FDS", "")
	if _, err := inheritedListeners(); err == nil {
		t.Error("no LISTEN_FDS was accepted")
	} else if !strings.Contains(err.Error(), "LISTEN_FDS") {
		t.Errorf("error does not name the variable: %v", err)
	}
}

func TestInheritedListenersRejectsBadCount(t *testing.T) {
	for _, v := range []string{"0", "-1", "nope", "1.5"} {
		t.Setenv("LISTEN_FDS", v)
		if _, err := inheritedListeners(); err == nil {
			t.Errorf("LISTEN_FDS=%q was accepted", v)
		}
	}
}

func TestInheritedListenersRejectsForeignListenPID(t *testing.T) {
	// The variable survives an exec into a process that never got the
	// fds, so a mismatch has to be refused rather than reading whatever
	// fd 3 happens to be.
	t.Setenv("LISTEN_FDS", "1")
	t.Setenv("LISTEN_PID", fmt.Sprint(os.Getpid()+1))
	_, err := inheritedListeners()
	if err == nil {
		t.Fatal("a foreign LISTEN_PID was accepted")
	}
	if !strings.Contains(err.Error(), "LISTEN_PID") {
		t.Errorf("error does not name the variable: %v", err)
	}
}

func TestConnFileReturnsTheSocket(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback tcp: %v", err)
	}
	defer ln.Close()
	go func() {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err == nil {
			defer c.Close()
			time.Sleep(100 * time.Millisecond)
		}
	}()
	conn, err := ln.Accept()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	defer conn.Close()
	f, err := connFile(conn)
	if err != nil {
		t.Fatalf("connFile: %v", err)
	}
	defer f.Close()
	if f.Fd() == 0 {
		t.Error("connFile returned fd 0")
	}
}

// buildHelper compiles slinit-inetd once for the end-to-end tests.
func buildHelper(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "slinit-inetd")
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		t.Fatalf("building helper: %v\n%s", err, out)
	}
	return bin
}

// startHelper runs the helper against a fresh listener, handing it the
// socket the way slinit does, and returns the address to dial.
func startHelper(t *testing.T, bin string, args ...string) (string, *exec.Cmd) {
	t.Helper()
	return startHelperOut(t, bin, nil, args...)
}

// startHelperOut is startHelper with the helper's stdout, which is the
// service's, going to stdout.
func startHelperOut(t *testing.T, bin string, stdout io.Writer, args ...string) (string, *exec.Cmd) {
	t.Helper()
	return startHelperIO(t, bin, stdout, os.Stderr, args...)
}

// startHelperIO is startHelperOut with the helper's stderr going to
// stderr.
func startHelperIO(t *testing.T, bin string, stdout, stderr io.Writer, args ...string) (string, *exec.Cmd) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback tcp: %v", err)
	}
	addr := ln.Addr().String()
	lf, err := ln.(*net.TCPListener).File()
	if err != nil {
		t.Fatalf("listener file: %v", err)
	}

	cmd := exec.Command(bin, args...)
	cmd.ExtraFiles = []*os.File{lf} // becomes fd 3 in the child
	cmd.Env = append(os.Environ(), "LISTEN_FDS=1")
	cmd.Stderr = stderr
	cmd.Stdout = stdout
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting helper: %v", err)
	}
	// The helper owns the socket now; this side must let go of both
	// copies or the test itself holds the port open.
	lf.Close()
	ln.Close()
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
	})
	// LISTEN_PID is deliberately unset here: the helper only enforces it
	// when present, and the test cannot know the child's pid in advance.
	return addr, cmd
}

func TestEndToEndConnectedSocketOnStdio(t *testing.T) {
	bin := buildHelper(t)
	// `cat` echoes stdin to stdout. Both are the connected socket, so a
	// line sent must come back — which is only true if the ACCEPTED fd
	// reached the child, not the listener.
	addr, _ := startHelper(t, bin, "--quiet", "--", "/bin/cat")

	var conn net.Conn
	var err error
	for i := 0; i < 50; i++ {
		conn, err = net.Dial("tcp", addr)
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dialling the helper: %v", err)
	}
	defer conn.Close()

	if _, err := conn.Write([]byte("ping\n")); err != nil {
		t.Fatalf("write: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 16)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got := string(buf[:n]); got != "ping\n" {
		t.Errorf("echo = %q, want %q", got, "ping\n")
	}
}

func TestEndToEndOneProcessPerConnection(t *testing.T) {
	bin := buildHelper(t)
	// Each instance prints its own pid, so two connections that report
	// different pids prove a process per connection rather than one
	// shared server.
	addr, _ := startHelper(t, bin, "--quiet", "--",
		"/bin/sh", "-c", "echo $$")

	readPID := func() string {
		var conn net.Conn
		var err error
		for i := 0; i < 50; i++ {
			conn, err = net.Dial("tcp", addr)
			if err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 32)
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		return strings.TrimSpace(string(buf[:n]))
	}

	first, second := readPID(), readPID()
	if first == "" || second == "" {
		t.Fatalf("no pid reported (%q, %q)", first, second)
	}
	if first == second {
		t.Errorf("both connections reported pid %s; expected one process per connection", first)
	}
}

func TestEndToEndDoesNotLeakDescriptors(t *testing.T) {
	bin := buildHelper(t)
	addr, cmd := startHelper(t, bin, "--quiet", "--", "/bin/cat")

	fdCount := func() int {
		entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", cmd.Process.Pid))
		if err != nil {
			t.Skipf("cannot read the helper's fd table: %v", err)
		}
		return len(entries)
	}

	exercise := func(n int) {
		for i := 0; i < n; i++ {
			conn, err := net.Dial("tcp", addr)
			if err != nil {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			conn.Write([]byte("x\n"))
			buf := make([]byte, 8)
			conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			conn.Read(buf)
			conn.Close()
		}
	}

	// Warm up first: the Go runtime opens epoll and pipe fds lazily, so
	// a baseline taken before any connection would count those as a
	// leak. The question is whether the count grows per connection.
	exercise(5)
	time.Sleep(500 * time.Millisecond)
	before := fdCount()

	exercise(25)
	time.Sleep(1 * time.Second)
	after := fdCount()

	// Every connection that leaked would add at least one fd, so 25
	// connections would move this by 25. A couple of fds of slack covers
	// a handler still being reaped as the count is taken.
	if after > before+3 {
		t.Errorf("fd count grew from %d to %d across 25 connections — "+
			"the parent is not closing its copy of the accepted socket",
			before, after)
	}
}

// scriptedListener returns the errors it is given, in order, then
// net.ErrClosed so serve ends.
type scriptedListener struct {
	errs  []error
	calls int
}

func (l *scriptedListener) Accept() (net.Conn, error) {
	l.calls++
	if len(l.errs) == 0 {
		return nil, net.ErrClosed
	}
	err := l.errs[0]
	l.errs = l.errs[1:]
	return nil, err
}
func (l *scriptedListener) Close() error   { return nil }
func (l *scriptedListener) Addr() net.Addr { return &net.UnixAddr{Name: "test", Net: "unix"} }

// Running out of descriptors is the moment a busy inetd most needs to
// keep its listener: the handlers finishing will free them. accept(2)
// reports it as EMFILE (or ENFILE, ENOBUFS, ENOMEM), which Go does not
// call a timeout, so serve has to recognise it itself and retry.
func TestServeKeepsAcceptingAfterResourceErrors(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM} {
		ln := &scriptedListener{errs: []error{
			&net.OpError{Op: "accept", Net: "tcp", Err: os.NewSyscallError("accept4", errno)},
		}}
		done := make(chan struct{})
		go func() {
			serve(ln, handler{argv: []string{"/bin/true"}, mode: fdsStdio, quiet: true}, make(chan struct{}, 1), nil)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("%v: serve did not return after the listener closed", errno)
		}
		if ln.calls != 2 {
			t.Errorf("%v: Accept called %d times, want 2 — serve gave up on the listener", errno, ln.calls)
		}
	}
}

// TestEndToEndMaxPerSource: --max-concurrent alone let one remote host
// hold every slot with idle connections. With --max-per-source 1 a
// second connection from the same IP is closed at once while the
// first is still being served.
func TestEndToEndMaxPerSource(t *testing.T) {
	bin := buildHelper(t)
	addr, _ := startHelper(t, bin, "--quiet", "--max-per-source", "1", "--", "/bin/cat")

	dial := func() net.Conn {
		t.Helper()
		var conn net.Conn
		var err error
		for i := 0; i < 50; i++ {
			conn, err = net.Dial("tcp", addr)
			if err == nil {
				return conn
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("dial: %v", err)
		return nil
	}
	echo := func(conn net.Conn) error {
		if _, err := conn.Write([]byte("ping\n")); err != nil {
			return err
		}
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 16)
		n, err := conn.Read(buf)
		if err != nil {
			return err
		}
		if got := string(buf[:n]); got != "ping\n" {
			return fmt.Errorf("echo = %q", got)
		}
		return nil
	}

	first := dial()
	defer first.Close()
	if err := echo(first); err != nil {
		t.Fatalf("first connection: %v", err)
	}
	second := dial()
	defer second.Close()
	if err := echo(second); err == nil {
		t.Error("a second connection from the same source was served past --max-per-source 1")
	}
	// The first holds its slot still; closing it frees the source.
	if err := echo(first); err != nil {
		t.Errorf("first connection after the refusal: %v", err)
	}
	first.Close()
	var err error
	for i := 0; i < 50; i++ {
		third := dial()
		err = echo(third)
		third.Close()
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Errorf("the source's slot was not released: %v", err)
	}
}

func TestSourceLimiter(t *testing.T) {
	var unlimited *sourceLimiter
	for i := 0; i < 3; i++ {
		if !unlimited.acquire("10.0.0.1") {
			t.Fatal("a nil limiter limited")
		}
	}
	l := newSourceLimiter(2)
	if !l.acquire("10.0.0.1") || !l.acquire("10.0.0.1") {
		t.Fatal("refused under the limit")
	}
	if l.acquire("10.0.0.1") {
		t.Error("third from one source accepted at limit 2")
	}
	if !l.acquire("10.0.0.2") {
		t.Error("another source refused")
	}
	if !l.acquire("") || !l.acquire("") || !l.acquire("") {
		t.Error("a source with no IP was limited")
	}
	l.release("10.0.0.1")
	if !l.acquire("10.0.0.1") {
		t.Error("release did not free a slot")
	}
}

// TestEndToEndChildHasNoListenEnv: the per-connection child gets a
// connected socket on stdio, not slinit's listeners, so LISTEN_FDS,
// LISTEN_PID, LISTEN_PIDFDID and LISTEN_FDNAMES must not reach it.
func TestEndToEndChildHasNoListenEnv(t *testing.T) {
	bin := buildHelper(t)
	t.Setenv("LISTEN_FDNAMES", "web")
	t.Setenv("LISTEN_PIDFDID", "12345")
	addr, _ := startHelper(t, bin, "--quiet", "--", "/bin/sh", "-c",
		`echo "${LISTEN_FDS-unset} ${LISTEN_PID-unset} ${LISTEN_FDNAMES-unset} ${LISTEN_PIDFDID-unset}"`)

	var conn net.Conn
	var err error
	for i := 0; i < 50; i++ {
		conn, err = net.Dial("tcp", addr)
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got := strings.TrimSpace(string(buf[:n])); got != "unset unset unset unset" {
		t.Errorf("child saw LISTEN_FDS LISTEN_PID LISTEN_FDNAMES LISTEN_PIDFDID = %q, want all unset", got)
	}
}

// TestEndToEndPeerSeesEOFWhenHandlerClosesStdio: the parent's copies of
// the accepted socket were held until the handler exited, so a handler
// that closes its stdio and keeps running left the peer without EOF.
// Classic inetd closes its copy right after fork.
func TestEndToEndPeerSeesEOFWhenHandlerClosesStdio(t *testing.T) {
	bin := buildHelper(t)
	addr, _ := startHelper(t, bin, "--quiet", "--",
		"/bin/sh", "-c", "echo hi; exec 0<&- 1>&- 2>&-; sleep 3")

	var conn net.Conn
	var err error
	for i := 0; i < 50; i++ {
		conn, err = net.Dial("tcp", addr)
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()

	start := time.Now()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	got, err := io.ReadAll(conn)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("read: %v (after %v)", err, elapsed)
	}
	if string(got) != "hi\n" {
		t.Errorf("read %q, want %q", got, "hi\n")
	}
	if elapsed > 1500*time.Millisecond {
		t.Errorf("EOF after %v; want it as soon as the handler closed its stdio, not when it exited (3s)", elapsed)
	}
}

// TestEndToEndSlotHeldUntilHandlerExits: closing the parent's socket copy
// early must not release the per-source slot early; it belongs to the
// handler process until it is reaped.
func TestEndToEndSlotHeldUntilHandlerExits(t *testing.T) {
	bin := buildHelper(t)
	addr, _ := startHelper(t, bin, "--quiet", "--max-per-source", "1", "--",
		"/bin/sh", "-c", "echo hi; exec 0<&- 1>&- 2>&-; sleep 2")

	readAll := func() string {
		t.Helper()
		var conn net.Conn
		var err error
		for i := 0; i < 50; i++ {
			conn, err = net.Dial("tcp", addr)
			if err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		defer conn.Close()
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		got, _ := io.ReadAll(conn)
		return string(got)
	}

	if got := readAll(); got != "hi\n" {
		t.Fatalf("first connection read %q, want %q", got, "hi\n")
	}
	// The first handler is still sleeping: its source slot is taken.
	if got := readAll(); got != "" {
		t.Errorf("second connection served (%q) while the first handler still runs under --max-per-source 1", got)
	}
	time.Sleep(2500 * time.Millisecond)
	if got := readAll(); got != "hi\n" {
		t.Errorf("after the first handler exited, read %q, want %q", got, "hi\n")
	}
}

// dialHelper connects to the helper, retrying while it starts up.
func dialHelper(t *testing.T, addr string) net.Conn {
	t.Helper()
	var conn net.Conn
	var err error
	for i := 0; i < 50; i++ {
		conn, err = net.Dial("tcp", addr)
		if err == nil {
			t.Cleanup(func() { conn.Close() })
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			return conn
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("dial: %v", err)
	return nil
}

// syncBuffer is a bytes.Buffer the helper's stdout copier and the test
// can use at once.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestEndToEndListenFDs: systemd hands an Accept=yes instance its
// connection as fd 3 with LISTEN_FDS=1, LISTEN_PID its own pid and
// LISTEN_FDNAMES "connection" (FileDescriptorName= if set), and with
// StandardInput=null its stdio is not the connection. slinit-inetd put
// the connection on stdio only, so a program that reads fd 3, as
// sd_listen_fds(3) has it, got nothing.
func TestEndToEndListenFDs(t *testing.T) {
	bin := buildHelper(t)
	for _, c := range []struct {
		names string // the helper's LISTEN_FDNAMES, from socket-fdname
		want  string
	}{
		{"", "connection"},
		{"varlink", "varlink"},
	} {
		t.Run(c.want, func(t *testing.T) {
			t.Setenv("LISTEN_FDNAMES", c.names)
			out := &syncBuffer{}
			addr, _ := startHelperOut(t, bin, out, "--quiet", "--fds=listen-fds", "--", "/bin/sh", "-c",
				`[ "$LISTEN_PID" = "$$" ] && p=pid-ok; echo "$LISTEN_FDS $LISTEN_FDNAMES $p" >&3; echo on-stdout; read l <&3; echo "got $l" >&3`)
			conn := dialHelper(t, addr)
			buf := make([]byte, 128)
			n, err := conn.Read(buf)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if got, want := strings.TrimSpace(string(buf[:n])), "1 "+c.want+" pid-ok"; got != want {
				t.Errorf("fd 3 said %q, want %q (LISTEN_FDS LISTEN_FDNAMES LISTEN_PID==$$)", got, want)
			}
			if _, err := conn.Write([]byte("ping\n")); err != nil {
				t.Fatalf("write: %v", err)
			}
			n, err = io.ReadFull(conn, buf[:len("got ping\n")])
			if err != nil {
				t.Fatalf("read back: %v (%q)", err, buf[:n])
			}
			if got := string(buf[:n]); got != "got ping\n" {
				t.Errorf("fd 3 answered %q, want %q", got, "got ping\n")
			}
			deadline := time.Now().Add(5 * time.Second)
			for !strings.Contains(out.String(), "on-stdout") && time.Now().Before(deadline) {
				time.Sleep(20 * time.Millisecond)
			}
			if !strings.Contains(out.String(), "on-stdout") {
				t.Errorf("the instance's stdout did not reach the service's stdout: %q", out.String())
			}
		})
	}
}

// TestEndToEndListenFDsExecFailureStaysOffTheConnection: under
// listen-fds the instance's stdio is the helper's own (the service's),
// so when the program cannot be executed after the fork, the error goes
// to the service's stderr and the peer only sees the connection close.
// Under the old both mode that message was written to the remote peer.
func TestEndToEndListenFDsExecFailureStaysOffTheConnection(t *testing.T) {
	bin := buildHelper(t)
	// Executable, so the lookup before the fork passes, but no format
	// execve knows (no #!, not ELF): ENOEXEC in the child.
	prog := filepath.Join(t.TempDir(), "not-a-program")
	if err := os.WriteFile(prog, []byte("\x00\x01 not a program\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	stderr := &syncBuffer{}
	stdout := &syncBuffer{}
	addr, _ := startHelperIO(t, bin, stdout, stderr, "--quiet", "--fds=listen-fds", "--", prog)
	conn := dialHelper(t, addr)
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("the peer was sent %q; an exec failure must not reach the connection", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(stderr.String(), "exec "+prog) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(stderr.String(), "exec "+prog) {
		t.Errorf("the service's stderr does not name the failed exec: %q", stderr.String())
	}
	if stdout.String() != "" {
		t.Errorf("the service's stdout got %q", stdout.String())
	}
}

// TestEndToEndListenFDsMissingProgram: the program is looked up before
// the fork, as without --fds, and an instance that cannot start leaves
// the helper serving.
func TestEndToEndListenFDsMissingProgram(t *testing.T) {
	bin := buildHelper(t)
	addr, cmd := startHelper(t, bin, "--quiet", "--fds=listen-fds", "--", "/nonexistent/prog")
	conn := dialHelper(t, addr)
	if n, _ := conn.Read(make([]byte, 1)); n != 0 {
		t.Errorf("read %d bytes from a connection with no instance", n)
	}
	if cmd.ProcessState != nil {
		t.Errorf("the helper exited: %v", cmd.ProcessState)
	}
}

// TestBadFDsMode: an unknown --fds is refused, and so is both, which
// systemd never does: with a stream on the socket it passes no
// LISTEN_FDS, and a handler that closes stdio and runs on would leave
// the peer without EOF while fd 3 still held the connection.
// TestEndToEndLimits: with --rlimit the helper runs itself again in front of
// the program. What that has to say, about a program it cannot run or a
// limit the kernel refuses, is for the service's log; the peer, possibly a
// stranger, gets nothing but the program's output. That includes the
// program's stderr in stdio mode, as without limits.
func TestEndToEndLimits(t *testing.T) {
	bin := buildHelper(t)
	plain := filepath.Join(t.TempDir(), "plain-file")
	if err := os.WriteFile(plain, []byte("\x00no program"), 0o755); err != nil {
		t.Fatal(err)
	}
	noInterp := filepath.Join(t.TempDir(), "no-interpreter")
	if err := os.WriteFile(noInterp, []byte("#!/nonexistent/interpreter\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	noExec := filepath.Join(t.TempDir(), "not-executable")
	if err := os.WriteFile(noExec, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const limit = "--rlimit=9:536870912:536870912"
	for _, c := range []struct {
		name      string
		args      []string
		peer, log string
	}{
		{"works", []string{limit, "--", "/bin/sh", "-c", "echo out; echo err >&2; for f in /proc/$$/fd/*; do [ ! -p $f ] || echo leaked $f; done"}, "out\nerr\n", ""},
		{"listen-fds", []string{limit, "--fds=listen-fds", "--", "/bin/sh", "-c", "echo fd3 >&3; echo err >&2"}, "fd3\n", "err\n"},
		{"missing", []string{limit, "--", "/run/private/internal-name"}, "", "/run/private/internal-name: no such file"},
		{"not executable", []string{limit, "--", noExec}, "", "permission denied"},
		{"no program", []string{limit, "--", plain}, "", "slinit-inetd: exec " + plain + ": exec format error\n"},
		{"no interpreter", []string{limit, "--", noInterp}, "", "slinit-inetd: exec " + noInterp + ": no such file or directory\n"},
		{"refused limit", []string{"--rlimit=9:200:100", "--", "/bin/true"}, "", "slinit-inetd: rlimit-as = 200:100: invalid argument\n"},
	} {
		var stderr syncBuffer
		addr, _ := startHelperIO(t, bin, io.Discard, &stderr, append([]string{"--quiet"}, c.args...)...)
		got, err := io.ReadAll(dialHelper(t, addr))
		if err != nil || string(got) != c.peer {
			t.Errorf("%s: the peer got %q (%v), want %q", c.name, got, err, c.peer)
		}
		deadline := time.Now().Add(5 * time.Second)
		for !strings.Contains(stderr.String(), c.log) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if !strings.Contains(stderr.String(), c.log) || c.log == "" && stderr.String() != "" {
			t.Errorf("%s: the log has %q, want %q", c.name, stderr.String(), c.log)
		}
	}
	out, err := exec.Command(bin, "--rlimit=9:x", "--", "/bin/true").CombinedOutput()
	if err == nil || !strings.Contains(string(out), "--rlimit") {
		t.Errorf("a bad --rlimit: %v, %q", err, out)
	}
}

func TestBadFDsMode(t *testing.T) {
	bin := buildHelper(t)
	for _, mode := range []string{"fd3", "both"} {
		out, err := exec.Command(bin, "--fds="+mode, "--", "/bin/true").CombinedOutput()
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() != 2 {
			t.Fatalf("--fds=%s: %v, want exit 2", mode, err)
		}
		if !strings.Contains(string(out), "--fds must be stdio or listen-fds") {
			t.Errorf("--fds=%s: the error does not say what --fds takes: %q", mode, out)
		}
	}
}

// tcpPair returns both ends of a loopback TCP connection: the server's,
// as accept returns it to handle, and the peer's.
func tcpPair(t *testing.T) (server, peer net.Conn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("no loopback tcp: %v", err)
	}
	defer ln.Close()
	peer, err = net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err = ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close(); server.Close() })
	peer.SetReadDeadline(time.Now().Add(10 * time.Second))
	return server, peer
}

// withSelf points the re-exec at proc and the fallback at self for the
// test.
func withSelf(t *testing.T, proc, self string) {
	t.Helper()
	oldProc, oldSelf := procSelfExe, selfPath
	procSelfExe, selfPath = proc, self
	t.Cleanup(func() { procSelfExe, selfPath = oldProc, oldSelf })
}

// TestListenFDsWithoutProc: under --fds=listen-fds the instance runs
// the helper again to set LISTEN_PID. That went through /proc/self/exe
// only, so with no /proc (a chroot, a root-directory, a sandbox) every
// connection failed, and the error named the program. The helper's own
// path, resolved at start, is the fallback.
func TestListenFDsWithoutProc(t *testing.T) {
	withSelf(t, filepath.Join(t.TempDir(), "no-proc", "self", "exe"), buildHelper(t))
	server, peer := tcpPair(t)
	h := handler{argv: []string{"/bin/sh", "-c", `[ "$LISTEN_PID" = "$$" ] && p=pid-ok; echo "$LISTEN_FDS $LISTEN_FDNAMES $p" >&3`},
		mode: fdsListen, fdname: defaultFDName, quiet: true}
	if err := handle(server, h); err != nil {
		t.Fatalf("handle: %v", err)
	}
	got, err := io.ReadAll(peer)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != "1 connection pid-ok\n" {
		t.Errorf("fd 3 said %q, want %q", got, "1 connection pid-ok\n")
	}
}

// TestListenFDsNamesTheHelperWhenItCannotRunItself: when neither way
// back to the helper works, the error says so, naming the helper and
// both paths tried, rather than reading as if the program were missing.
func TestListenFDsNamesTheHelperWhenItCannotRunItself(t *testing.T) {
	dir := t.TempDir()
	proc := filepath.Join(dir, "no-proc", "self", "exe")
	for _, self := range []string{"", filepath.Join(dir, "gone", "slinit-inetd")} {
		withSelf(t, proc, self)
		server, peer := tcpPair(t)
		err := handle(server, handler{argv: []string{"/bin/true"}, mode: fdsListen, fdname: defaultFDName, quiet: true})
		if err == nil {
			t.Fatalf("self %q: handle succeeded with no way to run the helper", self)
		}
		for _, want := range []string{"slinit-inetd", proc, self} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("self %q: the error does not name %q: %v", self, want, err)
			}
		}
		if got, _ := io.ReadAll(peer); len(got) != 0 {
			t.Errorf("self %q: the peer was sent %q", self, got)
		}
	}
}

func TestResolveSelf(t *testing.T) {
	fail := func() (string, error) { return "", errors.New("no /proc") }
	noPath := func(string) (string, error) { return "", errors.New("not found") }
	cwd, _ := os.Getwd()
	for _, tc := range []struct {
		name       string
		executable func() (string, error)
		arg0       string
		lookPath   func(string) (string, error)
		want       string
	}{
		{"executable", func() (string, error) { return "/usr/sbin/slinit-inetd", nil }, "x", noPath, "/usr/sbin/slinit-inetd"},
		{"absolute argv0", fail, "/sbin/slinit-inetd", noPath, "/sbin/slinit-inetd"},
		{"relative argv0", fail, "./bin/slinit-inetd", noPath, filepath.Join(cwd, "bin/slinit-inetd")},
		{"argv0 on PATH", fail, "slinit-inetd", func(string) (string, error) { return "/usr/bin/slinit-inetd", nil }, "/usr/bin/slinit-inetd"},
		{"nothing", fail, "slinit-inetd", noPath, ""},
	} {
		if got := resolveSelf(tc.executable, tc.arg0, tc.lookPath); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// sourcedConn is a connection that says it comes from remote.
type sourcedConn struct {
	*net.UnixConn
	remote net.Addr
}

func (c sourcedConn) RemoteAddr() net.Addr { return c.remote }

// chanListener accepts what is sent on conns.
type chanListener struct{ conns chan net.Conn }

func (l chanListener) Accept() (net.Conn, error) {
	if c, ok := <-l.conns; ok {
		return c, nil
	}
	return nil, net.ErrClosed
}
func (l chanListener) Close() error   { return nil }
func (l chanListener) Addr() net.Addr { return &net.TCPAddr{} }

// TestPerSourceIPv6Prefix: counted per address, a client with a /64 to
// pick from passed --max-per-source by using another address each time.
// With a prefix length the addresses of one prefix share the limit, and
// IPv4 clients, those of an IPv6 listener included, stay apart.
func TestPerSourceIPv6Prefix(t *testing.T) {
	ln := chanListener{make(chan net.Conn)}
	limit := newSourceLimiter(1)
	limit.v6Prefix = 64
	done := make(chan struct{})
	go func() {
		defer close(done)
		serve(ln, handler{argv: []string{"/bin/cat"}, mode: fdsStdio, quiet: true},
			make(chan struct{}, 16), limit)
	}()
	defer func() { close(ln.conns); <-done }()

	// served connects from ip and reports whether an instance echoed;
	// the connection stays open, so it keeps its slot.
	served := func(ip, zone string) bool {
		t.Helper()
		fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		conn := func(fd int) *net.UnixConn {
			f := os.NewFile(uintptr(fd), "pair")
			defer f.Close()
			c, err := net.FileConn(f)
			if err != nil {
				t.Fatal(err)
			}
			return c.(*net.UnixConn)
		}
		peer, ours := conn(fds[0]), conn(fds[1])
		t.Cleanup(func() { peer.Close() })
		ln.conns <- sourcedConn{ours, &net.TCPAddr{IP: net.ParseIP(ip), Port: 1, Zone: zone}}
		peer.SetDeadline(time.Now().Add(10 * time.Second))
		peer.Write([]byte("x")) // fails if refused already
		n, err := peer.Read(make([]byte, 1))
		if errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("%s: neither served nor closed", ip)
		}
		return n == 1
	}

	for _, tc := range []struct {
		ip, zone string
		want     bool
	}{
		{"2001:db8::1", "", true},
		{"2001:db8::2", "", false}, // same /64
		{"2001:db8::ffff:ffff:ffff:ffff", "", false},
		{"2001:db8:0:1::1", "", true}, // the next one
		{"192.0.2.1", "", true},
		{"192.0.2.2", "", true}, // ::ffff:/64 is not one source
		{"::ffff:192.0.2.3", "", true},
		{"192.0.2.1", "", false},
		{"fe80::1", "eth0", true},
		{"fe80::2", "eth0", false},
		{"fe80::1", "eth1", true},
	} {
		if got := served(tc.ip, tc.zone); got != tc.want {
			t.Errorf("%s%%%s: served %v, want %v", tc.ip, tc.zone, got, tc.want)
		}
	}
}
