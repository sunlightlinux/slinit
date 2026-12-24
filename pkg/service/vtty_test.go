package service

import (
	"net"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestOpenPTY(t *testing.T) {
	master, slavePath, err := openPTY()
	if err != nil {
		t.Fatalf("openPTY() failed: %v", err)
	}
	defer master.Close()

	if !strings.HasPrefix(slavePath, "/dev/pts/") {
		t.Errorf("unexpected slave path: %s", slavePath)
	}

	// Verify slave exists
	info, err := os.Stat(slavePath)
	if err != nil {
		t.Fatalf("slave %s not found: %v", slavePath, err)
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		t.Error("slave should be a character device")
	}
}

func TestVirtualTTY_CreateAndClose(t *testing.T) {
	tmpDir := vttyDir(t)

	vt, slavePath, err := OpenVirtualTTY("test-svc", 1024, tmpDir)
	if err != nil {
		t.Fatalf("OpenVirtualTTY failed: %v", err)
	}

	if slavePath == "" {
		t.Error("slavePath should not be empty")
	}

	// Socket should exist
	sockPath := vt.SocketPath()
	if _, err := os.Stat(sockPath); err != nil {
		t.Errorf("vtty socket not found: %v", err)
	}

	// Close should not panic
	vt.Close()

	// Socket should be removed
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Error("vtty socket should be removed after close")
	}

	// Double close should not panic
	vt.Close()
}

func TestVirtualTTY_RingBuffer(t *testing.T) {
	tmpDir := vttyDir(t)

	vt, slavePath, err := OpenVirtualTTY("ring-svc", 32, tmpDir)
	if err != nil {
		t.Fatalf("OpenVirtualTTY failed: %v", err)
	}
	defer vt.Close()

	// Write to slave side (simulates child process output)
	slave, err := os.OpenFile(slavePath, os.O_WRONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open slave failed: %v", err)
	}

	slave.WriteString("hello from pty\n")
	slave.Close()

	// Poll for the reader goroutine rather than sleeping a fixed 200 ms,
	// which failed 8 runs in 120 under CPU load (16 busy cores) with an
	// empty scrollback: slow, not lost — polled, 0 in 120 under the same
	// load. A reader that never delivers still fails, after 5 s.
	var scrollback []byte
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if scrollback = vt.Scrollback(); strings.Contains(string(scrollback), "hello from pty") {
			break
		}
	}
	if len(scrollback) == 0 {
		t.Error("scrollback should contain data")
	}
	if !strings.Contains(string(scrollback), "hello from pty") {
		t.Errorf("scrollback missing expected content: %q", string(scrollback))
	}
}

func TestVirtualTTY_RingBufferOverflow(t *testing.T) {
	tmpDir := vttyDir(t)

	// Small ring buffer
	vt, slavePath, err := OpenVirtualTTY("overflow-svc", 16, tmpDir)
	if err != nil {
		t.Fatalf("OpenVirtualTTY failed: %v", err)
	}
	defer vt.Close()

	slave, err := os.OpenFile(slavePath, os.O_WRONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open slave failed: %v", err)
	}

	// Write more than buffer size
	slave.WriteString("AAAAAAAAAABBBBBBBBBB")
	slave.Close()

	// The ring keeps the last 16 bytes. This used to check only <= 16,
	// which an empty scrollback passes, so it could not fail; it now
	// waits for the data and checks which bytes survived.
	want := "AAAAAABBBBBBBBBB"
	if !waitFor(5*time.Second, func() bool { return string(vt.Scrollback()) == want }) {
		t.Errorf("scrollback = %q, want the last 16 bytes %q", vt.Scrollback(), want)
	}
}

// waitFor polls cond until it holds or the timeout passes. The vtty
// tests used fixed sleeps, and under CPU load (16 busy cores) the reader
// or the accept loop was not there yet: 8 runs in 120 failed.
func waitFor(timeout time.Duration, cond func() bool) bool {
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

func TestVirtualTTY_ClientAttach(t *testing.T) {
	tmpDir := vttyDir(t)

	vt, slavePath, err := OpenVirtualTTY("attach-svc", 4096, tmpDir)
	if err != nil {
		t.Fatalf("OpenVirtualTTY failed: %v", err)
	}
	defer vt.Close()

	// Write some data to slave first (scrollback)
	slave, err := os.OpenFile(slavePath, os.O_WRONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open slave failed: %v", err)
	}
	slave.WriteString("pre-attach output\n")
	if !waitFor(5*time.Second, func() bool { return strings.Contains(string(vt.Scrollback()), "pre-attach output") }) {
		t.Error("the output never reached the scrollback")
	}

	// Connect a client
	conn, err := net.Dial("unix", vt.SocketPath())
	if err != nil {
		slave.Close()
		t.Fatalf("client connect failed: %v", err)
	}

	// Wait for the accept loop to register the client.
	if !waitFor(5*time.Second, func() bool { return vt.ClientCount() == 1 }) {
		t.Errorf("expected 1 client, got %d", vt.ClientCount())
	}

	// Client should receive scrollback
	buf := make([]byte, 4096)
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := conn.Read(buf)
	if err != nil {
		slave.Close()
		conn.Close()
		t.Fatalf("client read failed: %v", err)
	}
	received := string(buf[:n])
	if !strings.Contains(received, "pre-attach output") {
		t.Errorf("expected scrollback, got: %q", received)
	}

	// Write more data — should be forwarded to client
	slave.WriteString("live output\n")
	time.Sleep(200 * time.Millisecond)

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err = conn.Read(buf)
	if err != nil {
		slave.Close()
		conn.Close()
		t.Fatalf("client read live data failed: %v", err)
	}
	live := string(buf[:n])
	if !strings.Contains(live, "live output") {
		t.Errorf("expected live output, got: %q", live)
	}

	slave.Close()
	conn.Close()
}

func TestVirtualTTY_ClientInput(t *testing.T) {
	tmpDir := vttyDir(t)

	vt, slavePath, err := OpenVirtualTTY("input-svc", 4096, tmpDir)
	if err != nil {
		t.Fatalf("OpenVirtualTTY failed: %v", err)
	}
	defer vt.Close()

	// Open slave for reading (simulates child process reading stdin)
	slave, err := os.OpenFile(slavePath, os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open slave failed: %v", err)
	}
	defer slave.Close()

	// Connect client
	conn, err := net.Dial("unix", vt.SocketPath())
	if err != nil {
		t.Fatalf("client connect failed: %v", err)
	}
	defer conn.Close()

	// Client sends input
	conn.Write([]byte("user input\n"))
	time.Sleep(200 * time.Millisecond)

	// Read from slave (what child process would see)
	buf := make([]byte, 256)
	slave.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := slave.Read(buf)
	if err != nil {
		t.Fatalf("slave read failed: %v", err)
	}
	got := string(buf[:n])
	if !strings.Contains(got, "user input") {
		t.Errorf("expected 'user input', got: %q", got)
	}
}

func TestVirtualTTY_MultipleClients(t *testing.T) {
	tmpDir := vttyDir(t)

	vt, _, err := OpenVirtualTTY("multi-svc", 4096, tmpDir)
	if err != nil {
		t.Fatalf("OpenVirtualTTY failed: %v", err)
	}
	defer vt.Close()

	// Connect multiple clients
	conn1, err := net.Dial("unix", vt.SocketPath())
	if err != nil {
		t.Fatalf("client 1 connect failed: %v", err)
	}
	defer conn1.Close()

	conn2, err := net.Dial("unix", vt.SocketPath())
	if err != nil {
		t.Fatalf("client 2 connect failed: %v", err)
	}
	defer conn2.Close()

	if !waitFor(5*time.Second, func() bool { return vt.ClientCount() == 2 }) {
		t.Errorf("expected 2 clients, got %d", vt.ClientCount())
	}

	// Disconnect one
	conn1.Close()
	time.Sleep(200 * time.Millisecond)
}

// --- Benchmarks ---

func BenchmarkRingWrite_Small(b *testing.B) {
	vt := &VirtualTTY{
		ring:     make([]byte, 64*1024),
		ringSize: 64 * 1024,
	}
	data := make([]byte, 128)
	for i := range data {
		data[i] = byte(i)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		vt.ringWrite(data)
	}
}

func BenchmarkRingWrite_4KB(b *testing.B) {
	vt := &VirtualTTY{
		ring:     make([]byte, 64*1024),
		ringSize: 64 * 1024,
	}
	data := make([]byte, 4096)
	for i := range data {
		data[i] = byte(i)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		vt.ringWrite(data)
	}
}

func BenchmarkRingWrite_Wraparound(b *testing.B) {
	vt := &VirtualTTY{
		ring:      make([]byte, 1024),
		ringSize:  1024,
		ringStart: 900,
		ringLen:   1024,
	}
	data := make([]byte, 256)
	for i := range data {
		data[i] = byte(i)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		vt.ringWrite(data)
	}
}

func BenchmarkRingSnapshot(b *testing.B) {
	vt := &VirtualTTY{
		ring:      make([]byte, 64*1024),
		ringSize:  64 * 1024,
		ringStart: 50000,
		ringLen:   64 * 1024,
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = vt.ringSnapshot()
	}
}

// A client that stops reading must not stall the pump that drains the
// PTY. Without a write deadline the pump blocks in Write, the master
// stops being drained, and the service attached to this tty blocks on
// its own console output — one viewer freezing the thing it watches.
//
// The assertion is deliberately not "the write returned an error": that
// would only prove the deadline fired. It is that a client attaching
// afterwards still receives live output, which can only be true if the
// pump survived.
func TestVirtualTTY_WedgedClientDoesNotStallThePump(t *testing.T) {
	restore := vttyWriteDeadline
	vttyWriteDeadline = 200 * time.Millisecond
	defer func() { vttyWriteDeadline = restore }()

	tmpDir := vttyDir(t)
	vt, slavePath, err := OpenVirtualTTY("wedge-svc", 4096, tmpDir)
	if err != nil {
		t.Fatalf("OpenVirtualTTY failed: %v", err)
	}
	defer vt.Close()

	slave, err := os.OpenFile(slavePath, os.O_WRONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open slave failed: %v", err)
	}
	defer slave.Close()

	// A client that connects and never reads a byte.
	stuck, err := net.Dial("unix", vt.SocketPath())
	if err != nil {
		t.Fatalf("stuck client connect failed: %v", err)
	}
	defer stuck.Close()
	waitForClients(t, vt, 1)

	// Keep the service talking. More than any socket buffer will hold, so
	// the pump has to block on the silent client or drop it.
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		chunk := make([]byte, 4096)
		for i := range chunk {
			chunk[i] = 'x'
		}
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := slave.Write(chunk); err != nil {
				return
			}
		}
	}()
	defer func() { close(stop); <-done }()

	// The wedged client is dropped rather than waited on.
	waitForClients(t, vt, 0)

	// The real question: is the pump still running? A fresh client must
	// see output that is produced after the wedge.
	fresh, err := net.Dial("unix", vt.SocketPath())
	if err != nil {
		t.Fatalf("fresh client connect failed: %v", err)
	}
	defer fresh.Close()

	_ = fresh.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64)
	if _, err := fresh.Read(buf); err != nil {
		t.Fatalf("pump is stalled: a client attaching after the wedge read nothing: %v", err)
	}
}

func waitForClients(t *testing.T, vt *VirtualTTY, want int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if vt.ClientCount() == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("client count stayed at %d, wanted %d", vt.ClientCount(), want)
}

// A closed VirtualTTY must not read from the pty opened after it. Its
// reader used to keep the master's fd number and read it again after
// Close, and the kernel hands that number to the next pty opened: the
// old reader then took the new terminal's output, and it was lost. Close
// and reopen back to back is exactly that reuse, so this loops on it.
func TestVirtualTTYCloseDoesNotStealNextPTY(t *testing.T) {
	dir := vttyDir(t)
	for i := 0; i < 300; i++ {
		old, _, err := OpenVirtualTTY("steal-old", 4096, dir)
		if err != nil {
			t.Fatal(err)
		}
		old.Close()

		vt, slavePath, err := OpenVirtualTTY("steal-new", 4096, dir)
		if err != nil {
			t.Fatal(err)
		}
		slave, err := os.OpenFile(slavePath, os.O_WRONLY|syscall.O_NOCTTY, 0)
		if err != nil {
			vt.Close()
			t.Fatal(err)
		}
		slave.WriteString("mine\n")
		got := waitFor(2*time.Second, func() bool { return strings.Contains(string(vt.Scrollback()), "mine") })
		slave.Close()
		vt.Close()
		if !got {
			t.Fatalf("iteration %d: the new pty's output never reached its scrollback — a closed VirtualTTY's reader took it", i)
		}
	}
}

// failingListener fails every Accept with err and counts the calls.
type failingListener struct {
	err   error
	calls atomic.Int64
}

func (l *failingListener) Accept() (net.Conn, error) { l.calls.Add(1); return nil, l.err }
func (l *failingListener) Close() error              { return nil }
func (l *failingListener) Addr() net.Addr            { return &net.UnixAddr{Name: "test", Net: "unix"} }

// The accept loop runs inside PID 1. When accept fails for want of a
// descriptor — the state in which PID 1 can least afford it — retrying
// at once spins a CPU for as long as the condition lasts.
func TestVirtualTTYAcceptLoopBacksOffOnErrors(t *testing.T) {
	ln := &failingListener{err: &net.OpError{Op: "accept", Net: "unix",
		Err: os.NewSyscallError("accept4", syscall.EMFILE)}}
	vt := &VirtualTTY{listener: ln, stopCh: make(chan struct{})}
	done := make(chan struct{})
	go func() { vt.acceptLoop(); close(done) }()
	time.Sleep(300 * time.Millisecond)
	close(vt.stopCh)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("acceptLoop did not return after stopCh closed")
	}
	// 5+10+20+40+80+160 ms of backoff fits six calls in 300 ms.
	if n := ln.calls.Load(); n > 20 {
		t.Errorf("Accept retried %d times in 300ms: a busy loop", n)
	}
}

// A client dropped while its scrollback is still being written must not
// wedge the accept loop or Close. removeClient waits for the client's
// input forwarder to close done, and addClient used to start that
// forwarder only after the scrollback write succeeded: a client that
// never read made the write time out, removeClient then waited on a done
// channel nothing would ever close, and the accept loop was dead for good
// (as was Close, which waits on every client's done too).
func TestVirtualTTY_ScrollbackTimeoutDoesNotHangAccept(t *testing.T) {
	restore := vttyWriteDeadline
	vttyWriteDeadline = 100 * time.Millisecond
	defer func() { vttyWriteDeadline = restore }()

	// Scrollback far larger than any unix socket buffer, so a client that
	// never reads makes the scrollback write time out.
	const size = 4 << 20
	vt, _, err := OpenVirtualTTY("scrollback-hang-svc", size, vttyDir(t))
	if err != nil {
		t.Fatalf("OpenVirtualTTY failed: %v", err)
	}
	closed := false
	defer func() {
		if !closed {
			go vt.Close()
		}
	}()
	vt.mu.Lock()
	vt.ringWrite([]byte(strings.Repeat("s", size)))
	vt.mu.Unlock()

	stuck, err := net.Dial("unix", vt.SocketPath())
	if err != nil {
		t.Fatalf("stuck client connect failed: %v", err)
	}
	defer stuck.Close()
	waitForClients(t, vt, 1)
	waitForClients(t, vt, 0)

	// A second attach must still be served: it reads the whole scrollback.
	fresh, err := net.Dial("unix", vt.SocketPath())
	if err != nil {
		t.Fatalf("second client connect failed: %v", err)
	}
	defer fresh.Close()
	_ = fresh.SetReadDeadline(time.Now().Add(5 * time.Second))
	buf := make([]byte, 64*1024)
	got := 0
	for got < size {
		n, err := fresh.Read(buf)
		got += n
		if err != nil {
			t.Fatalf("accept loop is hung: second client read %d of %d scrollback bytes: %v", got, size, err)
		}
	}

	closeDone := make(chan struct{})
	go func() { vt.Close(); close(closeDone) }()
	select {
	case <-closeDone:
		closed = true
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return")
	}
}

// vttyDir is a socket directory for a virtual-TTY test. A unix socket
// path is limited to 108 bytes, and t.TempDir() under a long TMPDIR (go
// test points it at GOTMPDIR) put a service's socket past it: "bind:
// invalid argument", a failure of the test's machine, not of slinit. A
// short directory under /tmp keeps the path well inside the limit.
func vttyDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("/tmp", "vt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

// A wedged client that has also typed more than the service reads: its
// input forwarder is blocked writing to the master, because the slave's
// input queue is full, and closing the client's socket does not wake a
// write to the master. removeClient then waited on the forwarder for
// good, inside the pump, and the service's output stopped being drained
// — the freeze vttyWriteDeadline exists to prevent.
func TestVirtualTTY_WedgedTypingClientDoesNotStallThePump(t *testing.T) {
	restore := vttyWriteDeadline
	vttyWriteDeadline = 200 * time.Millisecond
	defer func() { vttyWriteDeadline = restore }()

	tmpDir := vttyDir(t)
	vt, slavePath, err := OpenVirtualTTY("wedge-type-svc", 4096, tmpDir)
	if err != nil {
		t.Fatalf("OpenVirtualTTY failed: %v", err)
	}
	// Close (below) is what finally unblocks the forwarder.
	defer vt.Close()

	// The service writes to its console and never reads its input. Its
	// writes carry a deadline so a stalled pump fails the test instead
	// of hanging it.
	slave, err := os.OpenFile(slavePath, os.O_WRONLY|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open slave failed: %v", err)
	}
	defer slave.Close()
	write := func(b []byte) error {
		_ = slave.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
		_, err := slave.Write(b)
		return err
	}

	stuck, err := net.Dial("unix", vt.SocketPath())
	if err != nil {
		t.Fatalf("stuck client connect failed: %v", err)
	}
	defer stuck.Close()
	waitForClients(t, vt, 1)

	// Type far more than the pty's input queue holds, never reading.
	go func() {
		line := []byte(strings.Repeat("y", 1023) + "\n")
		for i := 0; i < 1024; i++ {
			if _, err := stuck.Write(line); err != nil {
				return
			}
		}
	}()
	time.Sleep(300 * time.Millisecond)

	// Output until the silent client is dropped.
	chunk := []byte(strings.Repeat("x", 4095) + "\n")
	deadline := time.Now().Add(10 * time.Second)
	for vt.ClientCount() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("wedged client never dropped")
		}
		_ = write(chunk)
	}

	// Output produced after the drop must still reach the scrollback.
	deadline = time.Now().Add(3 * time.Second)
	for !strings.Contains(string(vt.Scrollback()), "MARKER-AFTER-WEDGE") {
		if time.Now().After(deadline) {
			t.Fatal("pump is stalled: output written after the wedged client was dropped never arrived")
		}
		_ = write([]byte("MARKER-AFTER-WEDGE\n"))
		time.Sleep(50 * time.Millisecond)
	}
}
