package service

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// A stalled log consumer — a logger SIGSTOPped by an operator, hung on a
// full disk, or simply slow — must never stop PID 1. These tests pin the
// paths an audit found where it did: work done while holding queueMu
// that waits on the consumer, so the state machine, the control socket
// and reaping all stopped with it. Each probes queueMu from another
// goroutine, the way the control server would.

// queueMuFree reports whether another goroutine can take queueMu within d.
func queueMuFree(set *ServiceSet, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if set.queueMu.TryLock() {
			set.queueMu.Unlock()
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// stopReturns fails when StopService(svc) does not come back.
func stopReturns(t *testing.T, set *ServiceSet, svc Service) {
	t.Helper()
	if _, ok := runWithin(5*time.Second, func() { set.StopService(svc) }); !ok {
		t.Errorf("StopService(%s) did not return within 5s", svc.Name())
	}
}

// runWithin runs f and reports whether it returned within d. f keeps
// running in the background when it does not.
func runWithin(d time.Duration, f func()) (time.Duration, bool) {
	done := make(chan struct{})
	t0 := time.Now()
	go func() { f(); close(done) }()
	select {
	case <-done:
		return time.Since(t0), true
	case <-time.After(d):
		return time.Since(t0), false
	}
}

// A shared logger that reads nothing (stopped) leaves the producer's mux
// reader blocked writing into a full pipe. Restarting the producer used
// to wait for that reader under queueMu — forever.
func TestSharedLoggerStalledProducerRestartKeepsQueueMuFree(t *testing.T) {
	set, _ := newTestSet()
	// Nobody reads mux.InputPipe(): the logger is stopped.
	if _, err := set.GetOrCreateSharedLogMux("logger", SharedLogMuxOptions{}); err != nil {
		t.Fatal(err)
	}
	svc := NewProcessService(set, "prod")
	svc.SetCommand([]string{"/bin/sh", "-c", "exec yes 0123456789012345678901234567890123456789"})
	svc.SetLogType(LogToPipe)
	svc.SetSharedLoggerName("logger")
	set.AddService(svc)
	set.StartService(svc)
	if got := waitState(t, svc, StateStarted, 5*time.Second); got != StateStarted {
		t.Fatalf("producer did not start: %v", got)
	}
	time.Sleep(300 * time.Millisecond) // let the 64 KiB mux pipe fill

	set.StopService(svc)
	if got := waitState(t, svc, StateStopped, 5*time.Second); got != StateStopped {
		t.Fatalf("producer did not stop: %v", got)
	}

	el, ok := runWithin(3*time.Second, func() { set.StartService(svc) })
	if !ok {
		t.Fatalf("restarting the producer of a stalled shared logger did not return within %v", el.Round(time.Millisecond))
	}
	if !queueMuFree(set, 2*time.Second) {
		t.Fatal("queueMu still held 2s after the producer restart")
	}
	stopReturns(t, set, svc)
}

// logfile + output-logger: slinit copies every line to the logger. With
// the logger stopped, that copy blocks the rotator's reader, and the
// auto-restart's logRotator.Close() waited for it under queueMu. The
// logfile stopping while the logger is stopped is the service's own
// backpressure, as on 4.0.2, and is not checked here: lines are never
// dropped for a logger that is merely slow (see
// TestOutputLoggerSlowGetsEveryLine). What must hold is that the
// restart happens and queueMu stays free.
func TestOutputLoggerStalledKeepsRestartAndQueueMu(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "svc.log")
	loggerSh := filepath.Join(dir, "logger.sh")
	writeExec(t, loggerSh, "#!/bin/sh\nkill -STOP $$\ncat >/dev/null\n")

	set, _ := newTestSet()
	svc := NewProcessService(set, "rot")
	svc.SetCommand([]string{"/bin/sh", "-c", "exec yes 0123456789012345678901234567890123456789"})
	svc.SetLogType(LogToFile)
	svc.SetLogFileDetails(logFile, 0o600, -1, -1)
	svc.SetOutputLogger([]string{loggerSh})
	svc.SetAutoRestart(RestartAlways)
	svc.SetRestartDelay(50 * time.Millisecond)
	set.AddService(svc)
	set.StartService(svc)
	defer stopReturns(t, set, svc)
	if got := waitState(t, svc, StateStarted, 5*time.Second); got != StateStarted {
		t.Fatalf("service did not start: %v", got)
	}

	time.Sleep(500 * time.Millisecond) // the logger's pipe is full by now
	if fileSize(logFile) == 0 {
		t.Fatal("nothing reached the logfile")
	}

	pid := svc.PID()
	_ = syscall.Kill(pid, syscall.SIGKILL)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p := svc.PID(); p > 0 && p != pid && svc.State() == StateStarted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p := svc.PID(); p <= 0 || p == pid {
		t.Errorf("auto-restart did not happen within 5s: state=%v pid=%d", svc.State(), p)
	}
	if !queueMuFree(set, 2*time.Second) {
		t.Fatal("queueMu held across the auto-restart of a service with a stalled output-logger")
	}
}

// A healthy output-logger that reads at about 1 MB/s, beside a
// logfile, while the service writes a 2 MB burst: the logger must get
// every byte, as it did on 4.0.2. A lossy queue in front of the logger
// passed it about 180 KB (measured) and dropped the rest.
func TestOutputLoggerSlowGetsEveryLine(t *testing.T) {
	const lines, lineLen = 20000, 100
	dir := t.TempDir()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got := make(chan int, 1)
	go func() { // the logger: about 1 byte per microsecond
		n := 0
		buf := make([]byte, 65536)
		t0 := time.Now()
		for {
			m, err := r.Read(buf)
			n += m
			if err != nil {
				got <- n
				return
			}
			if d := time.Duration(n)*time.Microsecond - time.Since(t0); d > 0 {
				time.Sleep(d)
			}
		}
	}()
	lr, err := NewLogRotator(LogRotatorConfig{FilePath: filepath.Join(dir, "log"),
		FilePerms: 0o644, FileUID: -1, FileGID: -1, Sink: w, LogLevelMax: -1, ServiceName: "burst"})
	if err != nil {
		t.Fatal(err)
	}
	pw0, err := lr.CreatePipe()
	if err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Dup(int(pw0.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	pw := os.NewFile(uintptr(fd), "service-stdout")
	lr.CloseWriteEnd()
	lr.StartReader()
	line := append(bytes.Repeat([]byte("a"), lineLen-1), '\n')
	for i := 0; i < lines; i++ {
		if _, err := pw.Write(line); err != nil {
			t.Fatal(err)
		}
	}
	pw.Close()
	// Let the reader reach EOF: Close() itself does not drain the pipe.
	lr.mu.Lock()
	done := lr.doneCh
	lr.mu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("rotator did not reach EOF within 10s")
	}
	lr.Close()
	w.Close() // the rotator does not own the sink
	if n := <-got; n != lines*lineLen {
		t.Errorf("a healthy 1 MB/s output-logger got %d of %d bytes", n, lines*lineLen)
	}
	if sz := fileSize(filepath.Join(dir, "log")); sz != lines*lineLen {
		t.Errorf("logfile has %d of %d bytes", sz, lines*lineLen)
	}
}

// Starting, stopping and unloading services with logfile + output-logger
// must leave nothing running behind them. A writer goroutine per rotator
// that only Close() ended was left for every service stopped for good
// (the rotator is closed only on a restart): 100 services left 100
// goroutines and 100 pipe descriptors (measured).
func TestOutputLoggerBesideLogfileLeavesNoGoroutine(t *testing.T) {
	dir := t.TempDir()
	set, _ := newTestSet()
	base := runtime.NumGoroutine()
	var svcs []*ProcessService
	for i := 0; i < 100; i++ {
		s := NewProcessService(set, fmt.Sprintf("s%d", i))
		s.SetCommand([]string{"/bin/sh", "-c", "echo hi; exec sleep 100"})
		s.SetLogType(LogToFile)
		s.SetLogFileDetails(filepath.Join(dir, fmt.Sprintf("s%d.log", i)), 0o600, -1, -1)
		s.SetOutputLogger([]string{"/bin/cat"})
		set.AddService(s)
		svcs = append(svcs, s)
	}
	for _, s := range svcs {
		set.StartService(s)
	}
	for _, s := range svcs {
		mustState(t, s, StateStarted, 5*time.Second)
	}
	for _, s := range svcs {
		set.StopService(s)
	}
	for _, s := range svcs {
		mustState(t, s, StateStopped, 5*time.Second)
	}
	for _, s := range svcs {
		set.UnloadService(s)
	}
	var n int
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if n = runtime.NumGoroutine(); n <= base+5 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("%d goroutines after start/stop/unload of 100 services, %d before", n, base)
}

func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// glibc's pututxline waits up to 10 s for a utmp lock any local user
// can hold with a read-only open. The utmp write for a getty used to run
// in startProcess under queueMu, so each start held it that long.
func TestUtmpWriteDoesNotHoldQueueMu(t *testing.T) {
	set, _ := newTestSet()
	release := make(chan struct{})
	defer close(release)
	set.OnUtmpCreate = func(id, line, mode string, pid int) { <-release }
	set.OnUtmpClear = func(id, line string) { <-release }

	svc := NewProcessService(set, "getty")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.SetUtmpDetails("tty1", "tty1")
	set.AddService(svc)

	el, ok := runWithin(2*time.Second, func() { set.StartService(svc) })
	if !ok {
		t.Fatalf("StartService waited %v on a blocked utmp write", el.Round(time.Millisecond))
	}
	if !queueMuFree(set, 2*time.Second) {
		t.Fatal("queueMu held while the utmp write is blocked")
	}
	stopReturns(t, set, svc)
}

// The utmp writes are queued, so a clear must never overtake the create
// for the same process — even when the create is slow and the process
// exits at once.
func TestUtmpClearNeverOvertakesCreate(t *testing.T) {
	set, _ := newTestSet()
	var mu sync.Mutex
	var calls []string
	cleared := make(chan struct{}, 8)
	set.OnUtmpCreate = func(id, line, mode string, pid int) {
		time.Sleep(200 * time.Millisecond)
		mu.Lock()
		calls = append(calls, "create")
		mu.Unlock()
	}
	set.OnUtmpClear = func(id, line string) {
		mu.Lock()
		calls = append(calls, "clear")
		mu.Unlock()
		cleared <- struct{}{}
	}

	svc := NewProcessService(set, "getty")
	svc.SetCommand([]string{"/bin/true"})
	svc.SetUtmpDetails("tty1", "tty1")
	set.AddService(svc)
	set.StartService(svc)
	select {
	case <-cleared:
	case <-time.After(5 * time.Second):
		t.Fatal("utmp entry never cleared")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) < 2 || calls[0] != "create" || calls[1] != "clear" {
		t.Fatalf("utmp writes out of order: %v", calls)
	}
}

// The utmp writes are queued, and shutdown writes its own utmp/wtmp
// records and then reboots or execs: a clear still queued then landed
// after the shutdown record, or never. FlushUtmp lets it land first,
// and gives up after its timeout on a write that is stuck.
func TestUtmpFlushWaitsForQueuedClears(t *testing.T) {
	set, _ := newTestSet()
	var cleared atomic.Bool
	release := make(chan struct{})
	set.OnUtmpClear = func(id, line string) {
		if id == "stuck" {
			<-release
			return
		}
		time.Sleep(200 * time.Millisecond)
		cleared.Store(true)
	}

	set.utmpClear("tty1", "tty1")
	if !set.FlushUtmp(5 * time.Second) {
		t.Fatal("FlushUtmp timed out on a 200 ms clear")
	}
	if !cleared.Load() {
		t.Fatal("FlushUtmp returned before the queued clear was written")
	}

	set.utmpClear("stuck", "tty2")
	defer close(release)
	el, ok := runWithin(2*time.Second, func() {
		if set.FlushUtmp(100 * time.Millisecond) {
			t.Error("FlushUtmp reported a stuck clear as written")
		}
	})
	if !ok {
		t.Fatalf("FlushUtmp waited %v on a stuck clear, past its 100 ms timeout", el.Round(time.Millisecond))
	}
}

// A log-forward-udp destination naming a host used to be resolved in
// startProcess under queueMu; with a resolver that does not answer that
// held it for 10 s. The resolver here is a socket that never replies.
func TestSyslogForwardHostNotResolvedUnderQueueMu(t *testing.T) {
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	saved := syslogForwardResolver
	syslogForwardResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "udp", silent.LocalAddr().String())
		},
	}
	defer func() { syslogForwardResolver = saved }()

	set, _ := newTestSet()
	svc := NewProcessService(set, "fwd")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.SetLogForward("loghost.invalid:514", "", 3, "")
	set.AddService(svc)

	el, ok := runWithin(2*time.Second, func() { set.StartService(svc) })
	if !ok {
		t.Fatalf("StartService waited %v on the syslog-forward lookup", el.Round(time.Millisecond))
	}
	if !queueMuFree(set, 2*time.Second) {
		t.Fatal("queueMu held during the syslog-forward lookup")
	}
	stopReturns(t, set, svc)
}

// A destination by host name gets the very first line: the lookup is
// done by that first Send, not in the background while lines are
// dropped (the first line never arrived, measured).
func TestSyslogForwardHostGetsFirstLine(t *testing.T) {
	rx, dest := listenUDP(t)
	defer rx.Close()
	_, port, _ := net.SplitHostPort(dest)
	fw, err := NewSyslogForwarder(net.JoinHostPort("localhost", port), "rfc3164", 3, "app", "svc", &syslogTestLogger{})
	if err != nil {
		t.Fatalf("NewSyslogForwarder: %v", err)
	}
	defer fw.Close()

	fw.Send([]byte("first line\n"))
	buf := make([]byte, 2048)
	_ = rx.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := rx.Read(buf)
	if err != nil {
		t.Fatalf("first line never arrived: %v", err)
	}
	if !strings.HasSuffix(string(buf[:n]), "first line") {
		t.Fatalf("unexpected packet %q", buf[:n])
	}
}

// The first line's lookup runs on the rotator's reader. A restart closes
// the old rotator under queueMu and waits for that reader, so a resolver
// that does not answer must not hold the restart for the lookup timeout.
func TestSyslogForwardLookupDoesNotHoldRestart(t *testing.T) {
	silent, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	saved := syslogForwardResolver
	syslogForwardResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "udp", silent.LocalAddr().String())
		},
	}
	defer func() { syslogForwardResolver = saved }()

	dir := t.TempDir()
	set, _ := newTestSet()
	svc := NewProcessService(set, "fwd")
	svc.SetCommand([]string{"/bin/sh", "-c", "echo hi; exec sleep 60"})
	svc.SetLogType(LogToFile)
	svc.SetLogFileDetails(filepath.Join(dir, "fwd.log"), 0o600, -1, -1)
	svc.SetLogForward("loghost.invalid:514", "", 3, "")
	svc.SetAutoRestart(RestartAlways)
	svc.SetRestartDelay(50 * time.Millisecond)
	set.AddService(svc)
	set.StartService(svc)
	defer func() {
		stopReturns(t, set, svc)
		mustState(t, svc, StateStopped, 5*time.Second)
		svc.logRotator.Close() // waits for the reader, which later tests would race with
	}()
	if got := waitState(t, svc, StateStarted, 5*time.Second); got != StateStarted {
		t.Fatalf("service did not start: %v", got)
	}
	time.Sleep(200 * time.Millisecond) // the reader is in the lookup now

	pid := svc.PID()
	_ = syscall.Kill(pid, syscall.SIGKILL)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if p := svc.PID(); p > 0 && p != pid && svc.State() == StateStarted {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if p := svc.PID(); p <= 0 || p == pid {
		t.Errorf("auto-restart did not happen within 3s: state=%v pid=%d", svc.State(), p)
	}
	if !queueMuFree(set, time.Second) {
		t.Fatal("queueMu held across the restart while the first line's lookup hangs")
	}
}
