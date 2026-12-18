package journald

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/journal"
)

// captureSink is a Sink that stashes every received event so tests can
// assert on the delivered payload. Safe for concurrent Handle calls
// because the read loop is single-threaded, but the mutex guards
// against surprise if that changes.
type captureSink struct {
	mu     sync.Mutex
	events []*journal.Event
	closed atomic.Bool
	// fail forces Handle to return an error, exercising the dropped-
	// counter path.
	fail bool
}

func (c *captureSink) Handle(evt *journal.Event) error {
	c.mu.Lock()
	c.events = append(c.events, evt)
	c.mu.Unlock()
	if c.fail {
		return os.ErrClosed
	}
	return nil
}

func (c *captureSink) Close() error {
	c.closed.Store(true)
	return nil
}

func (c *captureSink) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.events)
}

// tmpSocketPath returns a path inside a per-test directory so parallel
// runs don't collide on /run/slinit/events.sock (which we obviously
// can't touch during CI).
func tmpSocketPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "events.sock")
}

func TestReceiverBindAndReceive(t *testing.T) {
	journal.InitIDs("testhost")

	sink := &captureSink{}
	recv, err := NewReceiver(tmpSocketPath(t), sink)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recv.Run(ctx)

	// Emit via the same code path the real slinit uses.
	buf := journal.NewEventBuffer(4)
	e := journal.NewEmitter(buf, recv.Path())
	defer e.Close()

	if err := e.Emit(&journal.Event{Msg: "hello daemon", Unit: "svc", Prio: journal.PriorityInfo}); err != nil {
		t.Fatalf("emit: %v", err)
	}

	// Poll the sink briefly — recv is async. 250ms is plenty on a
	// local Unix socket; failing after that means real breakage.
	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if sink.len() >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := recv.Stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if !sink.closed.Load() {
		t.Fatal("sink.Close not called on Stop")
	}
	if got := sink.len(); got != 1 {
		t.Fatalf("received %d events, want 1", got)
	}
	if sink.events[0].Msg != "hello daemon" {
		t.Fatalf("wrong msg: %q", sink.events[0].Msg)
	}
	// SO_PASSCRED should have stamped OUR PID over what the emitter
	// wrote. (Since emitter runs in the same process, both are the
	// same PID — this test just proves the ancillary path fired
	// without erroring.)
	if sink.events[0].Pid != os.Getpid() {
		t.Fatalf("_pid: got %d, want %d", sink.events[0].Pid, os.Getpid())
	}
}

func TestReceiverStopIsIdempotent(t *testing.T) {
	sink := &captureSink{}
	recv, err := NewReceiver(tmpSocketPath(t), sink)
	if err != nil {
		t.Fatal(err)
	}
	recv.Run(context.Background())

	if err := recv.Stop(); err != nil {
		t.Fatal(err)
	}
	// Second Stop must not panic or error hard.
	if err := recv.Stop(); err != nil {
		t.Fatalf("second stop returned error: %v", err)
	}
}

func TestReceiverRemovesStaleSocket(t *testing.T) {
	path := tmpSocketPath(t)
	// Create a fake stale file — daemon should nuke it before bind.
	if err := os.WriteFile(path, []byte("stale"), 0644); err != nil {
		t.Fatal(err)
	}
	recv, err := NewReceiver(path, &captureSink{})
	if err != nil {
		t.Fatalf("bind failed despite stale file: %v", err)
	}
	if err := recv.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestReceiverNilSinkRejected(t *testing.T) {
	if _, err := NewReceiver(tmpSocketPath(t), nil); err == nil {
		t.Fatal("expected error for nil sink")
	}
}

func TestReceiverStatsCountDrops(t *testing.T) {
	journal.InitIDs("testhost")

	sink := &captureSink{fail: true}
	recv, err := NewReceiver(tmpSocketPath(t), sink)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recv.Run(ctx)

	buf := journal.NewEventBuffer(4)
	e := journal.NewEmitter(buf, recv.Path())
	defer e.Close()

	// 3 emits — all should be delivered but the sink rejects each,
	// so dropped counter climbs to 3 and received stays 0.
	for i := 0; i < 3; i++ {
		_ = e.Emit(&journal.Event{Msg: "drop me"})
	}

	deadline := time.Now().Add(250 * time.Millisecond)
	for time.Now().Before(deadline) {
		if _, dropped := recv.Stats(); dropped >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := recv.Stop(); err != nil {
		t.Fatal(err)
	}
	got, dropped := recv.Stats()
	if got != 0 {
		t.Fatalf("received=%d, want 0 (sink failing)", got)
	}
	if dropped < 3 {
		t.Fatalf("dropped=%d, want ≥3", dropped)
	}
}

func TestStdoutSinkClose(t *testing.T) {
	if err := (StdoutSink{}).Close(); err != nil {
		t.Fatal(err)
	}
}

// The receiver must check what it reads: an event over MaxFields, or with
// an out-of-range priority, used to go straight to the sink.
func TestReceiverDropsInvalidEvents(t *testing.T) {
	journal.InitIDs("testhost")
	sink := &captureSink{}
	recv, err := NewReceiver(tmpSocketPath(t), sink)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	recv.Run(ctx)

	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: recv.Path(), Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	many := map[string]string{}
	for i := 0; i <= journal.MaxFields; i++ {
		many[fmt.Sprintf("F%d", i)] = "x"
	}
	for _, e := range []*journal.Event{
		{Ts: 1, Prio: 99, Msg: "bad prio"},
		{Ts: 1, Prio: journal.PriorityInfo, Msg: "too many", Fields: many},
		{Ts: 1, Prio: journal.PriorityInfo, Msg: "good"},
	} {
		b, _ := json.Marshal(e)
		if _, err := conn.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if r, d := recv.Stats(); r+d >= 3 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	recv.Stop()
	if sink.len() != 1 || sink.events[0].Msg != "good" {
		var msgs []string
		for _, e := range sink.events {
			msgs = append(msgs, e.Msg)
		}
		t.Fatalf("sink got %q, want only the valid event", msgs)
	}
}

// Every user can send to it, and nothing sent as a descriptor is wanted.
func TestReceiverRefusesDescriptors(t *testing.T) {
	r, err := NewReceiver(tmpSocketPath(t), &captureSink{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.conn.Close()
	if refuses, supported := unixsock.RefusesFDs(r.conn); supported && !refuses {
		t.Error("the events socket takes descriptors")
	}
}

// Descriptors sent to the socket, and the sender's pidfd that comes with
// an empty message, are closed.
func TestReceiverClosesSentDescriptors(t *testing.T) {
	path := tmpSocketPath(t)
	sink := &captureSink{}
	r, err := NewReceiver(path, sink)
	if err != nil {
		t.Fatal(err)
	}
	if refuses, _ := unixsock.RefusesFDs(r.conn); refuses {
		t.Skip("the kernel refuses them")
	}
	r.Run(context.Background())
	defer r.Stop()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close()
	c, err := unix.Socket(unix.AF_UNIX, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(c)
	for _, body := range []string{"", "not an event"} {
		if err := unix.Sendmsg(c, []byte(body), unix.UnixRights(int(pr.Fd()), int(pr.Fd())), &unix.SockaddrUnix{Name: path}, 0); err != nil {
			t.Fatal(err)
		}
	}
	pr.Close()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := pw.Write([]byte("x")); errors.Is(err, unix.EPIPE) {
			return
		}
		if time.Now().After(end) {
			t.Fatal("the descriptors sent with the messages are still open")
		}
	}
}
