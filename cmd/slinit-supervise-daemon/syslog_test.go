package main

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// logSocket is a stand-in for /dev/log.
func logSocket(t *testing.T) *net.UnixConn {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "svd") // sun_path is short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	addr := &net.UnixAddr{Name: filepath.Join(dir, "log"), Net: "unixgram"}
	conn, err := net.ListenUnixgram("unixgram", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	old := syslogSocket
	syslogSocket = addr.Name
	t.Cleanup(func() { syslogSocket = old })
	return conn
}

func logged(t *testing.T, conn *net.UnixConn) string {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("nothing in the log: %v", err)
	}
	return string(buf[:n])
}

// TestSupervisorSaysWhyItGaveUp: without --verbose the supervisor ended
// without a word, and the daemon was just not there.
func TestSupervisorSaysWhyItGaveUp(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	conn := logSocket(t)
	opts := Options{Service: "web", Exec: sh, Args: []string{"-c", "exit 7"},
		PidFile: filepath.Join(t.TempDir(), "svc.pid"), RespawnMax: 1, RespawnPeriod: time.Minute}
	if code := runSupervisor(opts); code != exitInsufficientPri {
		t.Errorf("exit %d, want %d", code, exitInsufficientPri)
	}
	got := logged(t, conn)
	for _, want := range []string{"<27>", " supervise-daemon[", "]: web: ", "2 times", "exit status 7", "giving up"} {
		if !strings.Contains(got, want) {
			t.Errorf("logged %q, want %q in it", got, want)
		}
	}

	opts.Exec = "/no/such/daemon"
	if code := runSupervisor(opts); code != exitInsufficientPri {
		t.Errorf("exit %d, want %d", code, exitInsufficientPri)
	}
	if got := logged(t, conn); !strings.Contains(got, "/no/such/daemon") {
		t.Errorf("logged %q, want the daemon that cannot be started", got)
	}
}

// A log daemon that does not read must not hold up the supervisor.
func TestSyslogNotRead(t *testing.T) {
	logSocket(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		// Until its queue is full: then not even the first message of a
		// new connection gets through.
		for sent := 1; sent > 0; {
			conn, err := net.Dial("unixgram", syslogSocket)
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			for sent = 0; err == nil; sent++ {
				conn.SetWriteDeadline(time.Now().Add(50 * time.Millisecond))
				_, err = conn.Write([]byte("x"))
			}
			sent--
		}
		superErrorf(Options{Service: "web"}, "gave up")
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the supervisor waits for the log")
	}
}

// TestReasonWithoutASystemLog: --start named the system log, and there was
// none, as in many containers.
func TestReasonWithoutASystemLog(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	oldSocket, oldReport := syslogSocket, startReport
	defer func() { syslogSocket, startReport = oldSocket, oldReport }()
	syslogSocket, startReport = filepath.Join(t.TempDir(), "none"), w
	opts := Options{Service: "web", Exec: "/no/such/daemon", PidFile: filepath.Join(t.TempDir(), "svc.pid")}
	if code := runSupervisor(opts); code != exitInsufficientPri {
		t.Errorf("exit %d, want %d", code, exitInsufficientPri)
	}
	conn := logSocket(t)
	superErrorf(opts, "logged")
	if got := logged(t, conn); !strings.Contains(got, "web: logged") {
		t.Errorf("the log has %q", got)
	}
	w.Close()
	got := readStartReport(r)
	if !strings.HasPrefix(got, "web: cannot start the daemon: ") || !strings.Contains(got, "/no/such/daemon") {
		t.Errorf("--start is told %q, want the reason", got)
	}
	if strings.Contains(got, "logged") {
		t.Errorf("--start is told %q, which the log has", got)
	}
}

// The binary itself, with the machine's log or none: the pipe reaches the
// supervisor and nobody it starts.
func TestStartReportIsNotInherited(t *testing.T) {
	bin := buildBinary(t)
	dir := t.TempDir()
	out := filepath.Join(dir, "fds")
	_, daemon := startSupervised(t, bin, filepath.Join(dir, "svc.pid"),
		"--stdout", out, "--exec", "/bin/sh", "--", "-c", "ls -l /proc/$$/fd; echo end; exec sleep 60")
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		b, _ := os.ReadFile(out)
		if strings.Contains(string(b), "end\n") {
			if strings.Contains(string(b), "pipe:") {
				t.Errorf("the daemon %d holds a pipe:\n%s", daemon, b)
			}
			return
		}
		if time.Now().After(end) {
			t.Fatalf("no list of descriptors: %q", b)
		}
	}
}
