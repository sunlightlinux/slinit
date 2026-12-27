package main

import (
	"bufio"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/journal"
	"golang.org/x/sys/unix"
)

// pipeServer sends the subscriber msgs[0], and the rest once more is
// closed; the connection stays open.
func pipeServer(t *testing.T, more <-chan struct{}, msgs ...string) (sock string) {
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
		for i, msg := range msgs {
			if i == 1 {
				<-more
			}
			b, _ := (&journal.Event{Ts: int64(i + 1), Mts: int64(i + 1), BootID: testBoot1, Msg: msg}).MarshalJSONL()
			if control.WritePacket(c, control.RplyJournalEntry, b) != nil {
				return
			}
		}
		_, _, _ = control.ReadPacket(c) // until the client is gone
	}()
	return sock
}

// followProcess runs the follow in a process of its own, whose standard
// output is the pipe returned: what SIGPIPE does depends on that.
func followProcess(t *testing.T, args ...string) (*exec.Cmd, *os.File, <-chan error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	cmd := exec.Command(os.Args[0], "-test.run=^TestFollowProcess$")
	cmd.Env = append(os.Environ(), "FOLLOW_ARGS="+strings.Join(args, "\n"))
	cmd.Stdout, cmd.Stderr = w, os.Stderr
	err = cmd.Start()
	w.Close()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return cmd, r, done
}

func TestFollowProcess(t *testing.T) {
	args := os.Getenv("FOLLOW_ARGS")
	if args == "" {
		t.Skip("run by followProcess")
	}
	os.Args = append([]string{"slinit-journalctl"}, strings.Split(args, "\n")...)
	main()
	os.Exit(0)
}

func followEnds(t *testing.T, done <-chan error, file string) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("follow: %v, want exit status 0", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the follow did not end")
	}
	want := "s=1;b=" + testBoot1
	if b, err := os.ReadFile(file); err != nil || strings.TrimSpace(string(b)) != want {
		t.Errorf("cursor file %q, %v, want %q", b, err, want)
	}
}

// "-f --cursor-file F | head": the client died of SIGPIPE and stored
// nothing, so the next run showed the same entries again.
func TestFollowStoresCursorWhenReaderLeaves(t *testing.T) {
	file := filepath.Join(t.TempDir(), "cursor")
	more := make(chan struct{})
	sock := pipeServer(t, more, "one", "two", "three")
	_, r, done := followProcess(t, "--socket-path", sock, "-o", "cat", "-f", "--show-cursor", "--cursor-file", file)
	if line, err := bufio.NewReader(r).ReadString('\n'); line != "one\n" {
		t.Fatalf("first line %q, %v", line, err)
	}
	r.Close()
	close(more)
	followEnds(t, done, file)
}

// A follow held up by a reader that takes nothing needed a second signal,
// which ended it without the cursor.
func TestFollowSignalEndsBlockedWrite(t *testing.T) {
	file := filepath.Join(t.TempDir(), "cursor")
	more := make(chan struct{})
	close(more)
	// The second is more than a pipe holds.
	sock := pipeServer(t, more, "one", strings.Repeat("x", 30000))
	cmd, r, done := followProcess(t, "--socket-path", sock, "-o", "cat", "-f", "--show-cursor", "--cursor-file", file)
	if _, err := unix.FcntlInt(r.Fd(), unix.F_SETPIPE_SZ, 4096); err != nil {
		t.Fatal(err)
	}
	// "one" and the start of the second: its write is under way.
	buf := make([]byte, len("one\nx"))
	if _, err := io.ReadFull(r, buf); err != nil || string(buf) != "one\nx" {
		t.Fatalf("output %q, %v", buf, err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	followEnds(t, done, file)
}
