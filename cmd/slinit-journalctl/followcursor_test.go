package main

import (
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/journal"
)

// followServer sends the subscriber n entries, the i-th at time i, then
// calls sent, and closes the connection when hold is closed.
func followServer(t *testing.T, n int, sent func(), hold <-chan struct{}) (sock string) {
	t.Helper()
	sock = filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if _, _, err := control.ReadPacket(c); err != nil {
			return
		}
		for i := 1; i <= n; i++ {
			b, _ := (&journal.Event{Ts: int64(i), Mts: int64(i), BootID: testBoot1, Msg: "m"}).MarshalJSONL()
			if control.WritePacket(c, control.RplyJournalEntry, b) != nil {
				return
			}
		}
		sent()
		<-hold
	}()
	return sock
}

// -f with --cursor-file read the file and never wrote it: the next follow
// showed all of it again.
func TestFollowStoresCursor(t *testing.T) {
	file := filepath.Join(t.TempDir(), "cursor")
	hold := make(chan struct{})
	close(hold)
	run := func(n int, args ...string) string {
		t.Helper()
		sock := followServer(t, n, func() {}, hold)
		opts, err := parseArgs(append([]string{"--socket-path", sock, "-o", "cat", "-f"}, args...))
		if err != nil {
			t.Fatal(err)
		}
		out, err := captureStdout(t, func() error { return runQuery(opts) })
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := "s=3;b=" + testBoot1
	if out := run(3, "--cursor-file", file, "--show-cursor"); out != "m\nm\nm\n-- cursor: "+want+"\n" {
		t.Errorf("output %q", out)
	}
	if b, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(b)) != want {
		t.Errorf("cursor file %q, %v, want %q", b, err, want)
	}
	// Nothing shown: the file stays.
	if out := run(0, "--cursor-file", file, "--show-cursor"); out != "" {
		t.Errorf("output of nothing %q", out)
	}
	if b, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(b)) != want {
		t.Errorf("cursor file %q, %v after a follow that showed nothing", b, err)
	}
}

// Ctrl-C, which is how a follow ends, stores the cursor too.
func TestFollowStoresCursorOnSignal(t *testing.T) {
	file := filepath.Join(t.TempDir(), "cursor")
	hold := make(chan struct{})
	defer close(hold)
	sent := make(chan struct{})
	sock := followServer(t, 2, func() { close(sent) }, hold)
	opts, err := parseArgs([]string{"--socket-path", sock, "-o", "cat", "-f", "--cursor-file", file})
	if err != nil {
		t.Fatal(err)
	}
	// Ours keeps the signal from ending the test, were it not taken.
	keep := make(chan os.Signal, 1)
	signal.Notify(keep, syscall.SIGTERM)
	defer signal.Stop(keep)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	was := os.Stdout
	os.Stdout = w
	done := make(chan error, 1)
	go func() { done <- runQuery(opts) }()
	defer func() { os.Stdout = was; w.Close() }()
	<-sent
	var buf [4]byte // both entries are printed
	for n := 0; n < len(buf); {
		m, err := r.Read(buf[n:])
		if err != nil {
			t.Fatal(err)
		}
		n += m
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the signal did not end the follow")
	}
	if b, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(b)) != "s=2;b="+testBoot1 {
		t.Errorf("cursor file %q, %v", b, err)
	}
}
