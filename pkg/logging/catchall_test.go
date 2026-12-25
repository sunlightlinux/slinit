package logging

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/internal/util"
	"golang.org/x/sys/unix"
)

func TestCatchAllCaptures(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "catch-all.log")

	cal, err := StartCatchAll(logPath)
	if err != nil {
		t.Fatalf("StartCatchAll: %v", err)
	}

	// Write to stdout (fd 1) — this should be captured.
	os.Stdout.WriteString("hello from stdout\n")
	os.Stderr.WriteString("hello from stderr\n")

	// Give the drain goroutine time to process.
	time.Sleep(50 * time.Millisecond)

	cal.Stop()

	// Verify log file contains both messages.
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "hello from stdout") {
		t.Errorf("log missing stdout output; got:\n%s", content)
	}
	if !strings.Contains(content, "hello from stderr") {
		t.Errorf("log missing stderr output; got:\n%s", content)
	}
}

func TestCatchAllTimestamps(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "catch-all.log")

	cal, err := StartCatchAll(logPath)
	if err != nil {
		t.Fatalf("StartCatchAll: %v", err)
	}

	os.Stdout.WriteString("timestamped line\n")
	time.Sleep(50 * time.Millisecond)
	cal.Stop()

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}

	// Each line should have an ISO8601-style timestamp prefix.
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) == 0 {
		t.Fatal("empty log")
	}
	// Format: "2006-01-02T15:04:05.000 ..."
	if len(lines[0]) < 24 || lines[0][4] != '-' || lines[0][10] != 'T' {
		t.Errorf("line missing timestamp prefix: %q", lines[0])
	}
}

func TestCatchAllRestoresFDs(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "catch-all.log")

	cal, err := StartCatchAll(logPath)
	if err != nil {
		t.Fatalf("StartCatchAll: %v", err)
	}

	cal.Stop()

	// After Stop(), writing to stdout should not panic or error.
	_, err = os.Stdout.WriteString("after stop\n")
	if err != nil {
		t.Errorf("write after stop: %v", err)
	}
}

func TestCatchAllConsole(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "catch-all.log")

	cal, err := StartCatchAll(logPath)
	if err != nil {
		t.Fatalf("StartCatchAll: %v", err)
	}

	// Console() should return a valid writable file.
	cons := cal.Console()
	if cons == nil {
		t.Fatal("Console() returned nil")
	}

	cal.Stop()
}

func TestCatchAllDash(t *testing.T) {
	// logPath "-" means no file, console only.
	cal, err := StartCatchAll("-")
	if err != nil {
		t.Fatalf("StartCatchAll(-): %v", err)
	}

	os.Stdout.WriteString("console only line\n")
	time.Sleep(50 * time.Millisecond)
	cal.Stop()
	// No crash = pass; just verify no file was created.
}

// TestCatchAllReattachAfterRedirect reproduces the InitPID1 scenario:
// catch-all sets up the pipe, an early log message is written, then
// some other code (setupConsole in real life) Dup2s fd 1/2 to a
// different fd. Without ReattachStdoutErr, subsequent log messages
// bypass the pipe and the early message ends up flushed late by the
// drain goroutine — visibly out-of-order timestamps in the demo log.
//
// This test verifies that after ReattachStdoutErr, fd 1/2 are bound
// back to the pipe and a subsequent write reaches the catch-all log
// (i.e. it goes through the pipe→drain path, not the bypass path).
func TestCatchAllReattachAfterRedirect(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "catch-all.log")

	cal, err := StartCatchAll(logPath)
	if err != nil {
		t.Fatalf("StartCatchAll: %v", err)
	}
	defer cal.Stop()

	// Write before the simulated redirect — must reach the log.
	os.Stdout.WriteString("before-redirect\n")

	// Simulate setupConsole's Dup2: redirect fd 1/2 to a side file.
	sidePath := filepath.Join(dir, "side.log")
	side, err := os.OpenFile(sidePath, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open side: %v", err)
	}
	defer side.Close()
	if err := util.Dup2(int(side.Fd()), 1); err != nil {
		t.Fatalf("dup2 stdout to side: %v", err)
	}
	if err := util.Dup2(int(side.Fd()), 2); err != nil {
		t.Fatalf("dup2 stderr to side: %v", err)
	}
	// Through renewStdio, as setupConsole's caller would: a dropped
	// *os.File for fd 1 or 2 closes it when the GC finalizes it.
	renewStdio()

	// At this point fd 1/2 bypass the catch-all pipe.
	os.Stdout.WriteString("during-bypass\n")

	// Reattach — fd 1/2 should now go through the pipe again.
	if err := cal.ReattachStdoutErr(); err != nil {
		t.Fatalf("ReattachStdoutErr: %v", err)
	}

	os.Stdout.WriteString("after-reattach\n")

	// Drain.
	time.Sleep(80 * time.Millisecond)

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	log := string(logBytes)
	if !strings.Contains(log, "before-redirect") {
		t.Errorf("catch-all log missing 'before-redirect':\n%s", log)
	}
	if !strings.Contains(log, "after-reattach") {
		t.Errorf("catch-all log missing 'after-reattach' (Reattach failed):\n%s", log)
	}

	// 'during-bypass' must NOT appear in the catch-all — it went to
	// the side file, proving the bypass scenario was real and the
	// reattach actually flipped the redirect back.
	if strings.Contains(log, "during-bypass") {
		t.Errorf("catch-all log unexpectedly contains 'during-bypass' — bypass scenario didn't trigger:\n%s", log)
	}
	sideBytes, _ := os.ReadFile(sidePath)
	if !strings.Contains(string(sideBytes), "during-bypass") {
		t.Errorf("side file missing 'during-bypass'; got:\n%s", sideBytes)
	}
}

func TestCatchAllStopIdempotent(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "catch-all.log")

	cal, err := StartCatchAll(logPath)
	if err != nil {
		t.Fatalf("StartCatchAll: %v", err)
	}

	// Stop multiple times should not panic.
	cal.Stop()
	cal.Stop()
	cal.Stop()
}

// drainThrough runs the drain over a pipe with the given line ending, feeds
// it, and returns what reached the console.
func drainThrough(t *testing.T, eol string, feed func(c *CatchAllLogger)) string {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	consR, consW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c := &CatchAllLogger{pipeR: pr, pipeW: pw, console: consW, consoleEOL: eol}
	c.wg.Add(1)
	go c.drain()
	feed(c)
	pw.Close()
	c.wg.Wait()
	consW.Close()
	out, err := io.ReadAll(consR)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// A line the logger ends with "\r\n" for a terminal reaches it that way. The
// scanner strips the "\r", and the drain used to end every line with a bare
// "\n", so as PID 1 the shutdown lines staircased under sudo's raw mode.
// Every line gets it, not only the logger's: a child's too.
func TestCatchAllConsoleLineEndings(t *testing.T) {
	feed := func(c *CatchAllLogger) {
		l := New(LevelInfo)
		l.SetOutput(c.pipeW)
		l.SetConsoleIsTTY(true)
		l.SetBootConsole(true, false)
		l.SetShutdownConsole(true)
		l.ServiceStopped("sshd")
		fmt.Fprintln(c.pipeW, "a child's own line")
	}
	got := drainThrough(t, "\r\n", feed)
	if !strings.Contains(got, "[STOPPD] sshd\r\n") || !strings.Contains(got, "a child's own line\r\n") {
		t.Errorf("terminal console got %q", got)
	}
	for i := 0; i < len(got); i++ {
		if got[i] == '\n' && (i == 0 || got[i-1] != '\r') {
			t.Fatalf("a bare newline at %d reached the terminal: %q", i, got)
		}
	}
	if got := drainThrough(t, "\n", func(c *CatchAllLogger) { fmt.Fprintln(c.pipeW, "line") }); got != "line\n" {
		t.Errorf("a pipe console got %q", got)
	}
}

// What was written before the mute still reaches the console: it used to be
// overtaken, and the boot's last "[ OK ]" never showed.
func TestCatchAllMuteKeepsWhatWasWrittenBefore(t *testing.T) {
	got := drainThrough(t, "\n", func(c *CatchAllLogger) {
		fmt.Fprintln(c.pipeW, "[ OK ] getty-tty1")
		c.SetConsoleMuted(true)
		fmt.Fprintln(c.pipeW, "after the mute")
	})
	if got != "[ OK ] getty-tty1\n" {
		t.Errorf("console got %q", got)
	}
}

// Flush returns once a slow console has every line written before it, a
// child's unterminated one included.
func TestCatchAllFlushWaitsForASlowConsole(t *testing.T) {
	c, consR, _ := flushRig(t)
	got := make(chan string)
	go func() {
		time.Sleep(100 * time.Millisecond)
		b := make([]byte, 256*1024)
		n := 0
		for !strings.Contains(string(b[max(n-64, 0):n]), "partial\n") {
			m, err := consR.Read(b[n:])
			if err != nil {
				break
			}
			n += m
		}
		got <- string(b[:n])
	}()
	// More than the console's pipe takes while nobody reads it.
	line := strings.Repeat("x", 1000)
	for range 100 {
		fmt.Fprintln(c.pipeW, line)
	}
	fmt.Fprint(c.pipeW, "partial")
	if !c.Flush(20 * time.Second) {
		t.Fatal("Flush gave up")
	}
	if n := c.consoleLines.Load(); n != 101 {
		t.Errorf("%d lines on the console when Flush returned, want 101", n)
	}
	if out := <-got; strings.Count(out, line) != 100 || strings.Contains(out, "\x00") {
		t.Errorf("the console got %d lines, %q at the end", strings.Count(out, line), out[max(len(out)-80, 0):])
	}
}

// A console that takes nothing does not hold Flush past its limit.
func TestCatchAllFlushGivesUpOnAStoppedConsole(t *testing.T) {
	c, consR, _ := flushRig(t)
	// Not always 64 KiB: a user with many pipes gets small ones.
	size := 0
	rc, err := consR.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	if cerr := rc.Control(func(fd uintptr) { size, err = unix.FcntlInt(fd, unix.F_GETPIPE_SZ, 0) }); cerr != nil || err != nil {
		t.Fatal(cerr, err)
	}
	go func() {
		for range 400 { // the console's pipe, the queue and our own pipe
			if _, err := fmt.Fprintln(c.pipeW, strings.Repeat("x", 1000)); err != nil {
				return
			}
		}
	}()
	// More than the console's pipe takes, so it is stuck and stays so.
	reached := func() int64 { return int64(c.consoleLines.Load())*1001 + c.consoleQueued.Load() }
	for end := time.Now().Add(30 * time.Second); reached() < int64(size)+10_000; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d bytes have reached the console's queue after 30 s", reached())
		}
	}
	start := time.Now()
	if c.Flush(200 * time.Millisecond) {
		t.Error("Flush says all is written")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("Flush took %v", d)
	}
}

// After Stop there is nothing left to wait for.
func TestCatchAllFlushAfterStop(t *testing.T) {
	c, _, pw := flushRig(t)
	pw.Close()
	c.wg.Wait()
	start := time.Now()
	if !c.Flush(20*time.Second) || time.Since(start) > 10*time.Second {
		t.Errorf("Flush waited %v for a logger that is stopped", time.Since(start))
	}
}

func flushRig(t *testing.T) (c *CatchAllLogger, consR, pipeW *os.File) {
	t.Helper()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	consR, consW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	c = &CatchAllLogger{pipeR: pr, pipeW: pw, console: consW, consoleEOL: "\n"}
	c.wg.Add(1)
	go c.drain()
	t.Cleanup(func() {
		consR.Close() // first: the tee may be blocked on it
		pw.Close()
		c.wg.Wait()
		consW.Close()
	})
	return c, consR, pw
}

// A mute behind a child's unterminated output keeps that output and mutes.
func TestCatchAllMuteAfterPartialLine(t *testing.T) {
	got := drainThrough(t, "\n", func(c *CatchAllLogger) {
		fmt.Fprint(c.pipeW, "partial")
		c.SetConsoleMuted(true)
		fmt.Fprintln(c.pipeW, "after")
	})
	if got != "partial\n" {
		t.Errorf("console got %q", got)
	}
}

// A real terminal is recognised, a pipe is not.
func TestStartCatchAllDetectsATerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if _, err := unix.IoctlGetTermios(int(w.Fd()), unix.TCGETS); err == nil {
		t.Error("a pipe reads as a terminal")
	}
	ptmx, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("no pty here: %v", err)
	}
	defer ptmx.Close()
	if _, err := unix.IoctlGetTermios(int(ptmx.Fd()), unix.TCGETS); err != nil {
		t.Errorf("a pty does not read as a terminal: %v", err)
	}
}

// A line longer than the scanner's 256 KiB cap made Scan return false:
// the drain exited, nobody read the pipe again, and PID 1's next write
// to its own stderr blocked forever once the pipe filled. Long lines are
// now passed on in pieces and the drain keeps reading.
func TestCatchAllSurvivesOverlongLine(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	consR, consW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// Read the console as it goes (the long line exceeds a pipe's
	// buffer), counting the long line's bytes and keeping the tail.
	type result struct {
		ys   int
		tail string
	}
	consOut := make(chan result, 1)
	go func() {
		var res result
		buf := make([]byte, 32*1024)
		for {
			n, err := consR.Read(buf)
			res.ys += bytes.Count(buf[:n], []byte("y"))
			res.tail += string(buf[max(0, n-32):n])
			res.tail = res.tail[max(0, len(res.tail)-32):]
			if err != nil {
				consOut <- res
				return
			}
		}
	}()
	c := &CatchAllLogger{pipeR: pr, pipeW: pw, console: consW, consoleEOL: "\n"}
	c.wg.Add(1)
	go c.drain()

	long := bytes.Repeat([]byte("y"), catchAllMaxLine+1024)
	long = append(long, '\n')
	done := make(chan error, 1)
	go func() {
		_, err := pw.Write(long)
		if err == nil {
			_, err = pw.Write([]byte("the next line\n"))
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("write: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("writing after an overlong line blocked: the drain stopped reading")
	}
	pw.Close()
	c.wg.Wait()
	consW.Close()
	got := <-consOut
	if !strings.HasSuffix(got.tail, "\nthe next line\n") {
		t.Errorf("console did not get the line after the long one (tail %q)", got.tail)
	}
	if got.ys != len(long)-1 {
		t.Errorf("console got %d of the long line's %d bytes", got.ys, len(long)-1)
	}
}
