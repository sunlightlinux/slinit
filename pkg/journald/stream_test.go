package journald

import (
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/pkg/journal"
)

func startStream(t *testing.T) (*StreamServer, *keepSink, string) {
	t.Helper()
	path := tmpSocketPath(t)
	sink := &keepSink{}
	s, err := NewStreamServer(path, NewClients(sink))
	if err != nil {
		t.Fatal(err)
	}
	s.Run()
	t.Cleanup(func() { s.Stop() })
	return s, sink, path
}

func dialStream(t *testing.T, path string) net.Conn {
	t.Helper()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func TestStream(t *testing.T) {
	_, sink, path := startStream(t)
	conn := dialStream(t, path)
	long := strings.Repeat("l", streamLineMax)
	for _, part := range []string{
		"id", "ent\nother.service\n", "30\n1\n0\n0\n0\nplain\n<2>level\n\n<9>no level\nnul\x00split", " in two\n",
		long + "rest\n", "at the end",
	} {
		if _, err := io.WriteString(conn, part); err != nil {
			t.Fatal(err)
		}
	}
	conn.Close()
	e := sink.find(t, "at the end")
	if e.SyslogIdentifier != "ident" || e.Prio != 6 || e.Fields["SYSLOG_FACILITY"] != "3" || e.Pid != os.Getpid() ||
		e.Transport != journal.TransportStdout {
		t.Errorf("%+v", *e)
	}
	// The unit is root's to name.
	if want := map[bool]string{true: "other"}[os.Getuid() == 0]; e.Unit != want {
		t.Errorf("unit %q, want %q", e.Unit, want)
	}
	if e := sink.find(t, "level"); e.Prio != 2 {
		t.Errorf("priority %d, want 2", e.Prio)
	}
	for _, m := range []string{"plain", "<9>no level", "nul", "split in two", long, "rest"} {
		sink.find(t, m)
	}
	if len(sink.evts) != 8 {
		t.Errorf("%d entries, want 8", len(sink.evts))
	}
}

func TestStreamRefusesOtherTalk(t *testing.T) {
	_, sink, path := startStream(t)
	for _, in := range []string{
		"id\n\nx\n0\n0\n0\n0\nm\n", "id\n\n1000\n0\n0\n0\n0\nm\n", "id\n\n6\nmaybe\n0\n0\n0\nm\n", "id\x00\n6\n0\n0\n0\n0\nm\n",
		strings.Repeat("x", 300) + "\n\n6\n0\n0\n0\n0\nm\n",
	} {
		conn := dialStream(t, path)
		io.WriteString(conn, in)
		conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := conn.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
			t.Errorf("%.20q: not hung up on: %v", in, err)
		}
	}
	if len(sink.evts) != 0 {
		t.Errorf("stored %d entries", len(sink.evts))
	}
}

// One user has only so many connections, idle ones do not keep the others
// from being served, and Stop does not wait for them.
func TestStreamConnections(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root has no limit of its own")
	}
	s, sink, path := startStream(t)
	var conns []net.Conn
	count := func() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.conns) }
	wait := func(n int) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); count() != n; time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%d connections, want %d", count(), n)
			}
		}
	}
	for range streamsPerUID {
		conns = append(conns, dialStream(t, path))
	}
	wait(streamsPerUID)
	extra := dialStream(t, path)
	extra.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := extra.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Errorf("one more was let in: %v", err)
	}
	conns[0].Close()
	wait(streamsPerUID - 1)
	conn := dialStream(t, path)
	io.WriteString(conn, "i\n\n6\n0\n0\n0\n0\nserved\n")
	sink.find(t, "served")
	done := make(chan struct{})
	go func() { s.Stop(); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop waits for idle clients")
	}
}

func FuzzStream(f *testing.F) {
	f.Add([]byte("id\nu.service\n30\n1\n0\n0\n0\nline\n<3>x\n"), 5)
	f.Add([]byte("id\n\n6\n0\n0\n0\n0\na\x00b\n\n"), 1)
	f.Fuzz(func(t *testing.T, data []byte, step int) {
		sink := &keepSink{}
		st := &stream{s: &StreamServer{c: NewClients(sink)}}
		step = max(step%5000, 1)
		var pending []byte
		ok := true
		for rest := data; ok && len(rest) > 0; {
			n := min(step, len(rest))
			if pending, ok = st.scan(append(pending, rest[:n]...)); len(pending) >= streamLineMax {
				t.Fatalf("%d bytes held", len(pending))
			}
			rest = rest[n:]
		}
		size := 0
		for _, e := range sink.evts {
			if size += len(e.Msg); len(e.Msg) > streamLineMax || !e.Prio.Valid() || st.header < streamHeaderLines {
				t.Fatalf("%.100v after %d header lines", *e, st.header)
			}
		}
		if size > len(data) {
			t.Fatalf("%d bytes stored of %d", size, len(data))
		}
	})
}

func newTestStream(sink Sink, peer, writer unix.Ucred) *stream {
	return &stream{s: &StreamServer{c: NewClients(sink)}, peer: peer, uc: writer}
}

// A service is named by root who connected, not by one who gave root the
// connection.
func TestStreamUnitIsRootsWord(t *testing.T) {
	root, user := unix.Ucred{Pid: 1}, unix.Ucred{Pid: 1, Uid: 4300}
	for _, c := range []struct {
		peer, writer unix.Ucred
		want         string
	}{{root, root, "web"}, {user, root, ""}, {root, user, ""}, {user, user, ""}} {
		st := newTestStream(&keepSink{}, c.peer, c.writer)
		if _, ok := st.scan([]byte("id\nweb.service\n6\n0\n0\n0\n0\n")); !ok || st.unit != c.want {
			t.Errorf("connected by %d, written by %d: unit %q, want %q", c.peer.Uid, c.writer.Uid, st.unit, c.want)
		}
	}
}

// Empty lines are no entries, and count against the rate limit.
func TestStreamEmptyLinesCount(t *testing.T) {
	sink := &keepSink{}
	user := unix.Ucred{Pid: 1, Uid: 4300}
	st := newTestStream(sink, user, user)
	st.scan([]byte("id\n\n6\n0\n0\n0\n0\n" + strings.Repeat("\n", journal.UIDRateLimit(4300)) + "one more\n"))
	if len(sink.evts) != 0 {
		t.Errorf("stored %q past the limit", sink.evts[0].Msg)
	}
}

// All the lines past the limit are counted, not only the first of a read.
func TestStreamCountsSuppressed(t *testing.T) {
	user := unix.Ucred{Pid: 1, Uid: 4300}
	st := newTestStream(&keepSink{}, user, user)
	st.scan([]byte("id\n\n6\n0\n0\n0\n0\n" + strings.Repeat("a\n", journal.UIDRateLimit(4300)) + strings.Repeat("\n\x00b\n", 100) + "part"))
	if _, dropped := st.s.c.Stats(); dropped != 300 {
		t.Errorf("%d counted, want 300", dropped)
	}
}

// The start of a line that another process, or the end of the stream, cuts
// off has its writer's ids and no name: nothing tells that the pid is still
// the writer's.
func TestStreamCutLineHasNoNames(t *testing.T) {
	sink := &keepSink{}
	me := unix.Ucred{Pid: int32(os.Getpid()), Uid: 4300}
	st := newTestStream(sink, me, me)
	pending, _ := st.received(nil, []byte("id\n\n6\n0\n0\n0\n0\nwhole\ncut"), credOOB(os.Getpid(), 4300))
	st.received(pending, []byte("other\n"), credOOB(1, 4300))
	if len(sink.evts) != 3 {
		t.Fatalf("%d entries, want 3", len(sink.evts))
	}
	if e := sink.evts[0]; e.Comm == "" {
		t.Errorf("a whole line has no name: %+v", *e)
	}
	if e := sink.evts[1]; e.Msg != "cut" || e.Pid != os.Getpid() || e.Comm+e.Exe+e.Cmdline != "" {
		t.Errorf("%+v", *e)
	}

	_, sink, path := startStream(t)
	conn := dialStream(t, path)
	io.WriteString(conn, "id\n\n6\n0\n0\n0\n0\nthe end")
	conn.Close()
	if e := sink.find(t, "the end"); e.Pid != os.Getpid() || e.Comm+e.Exe+e.Cmdline != "" {
		t.Errorf("at the end of the stream: %+v", *e)
	}
}

// The names slinit prints or reads for its own are not a user's to send.
func TestReservedFieldsDropped(t *testing.T) {
	for _, uid := range []int{4300, 0} {
		sink := &keepSink{}
		c := NewClients(sink)
		c.handleNative(newReceiver("", nil), []byte("MESSAGE=m\nUNIT=a\nTS_NSEC=1\nMTS_NSEC=1\nSLINIT_TARGET_PID=1\nKEPT=1\n"), credOOB(1, uid), 0)
		r := newReceiver("", nil)
		r.sink, r.limit = sink, journal.NewUIDLimiter()
		evt := &journal.Event{Msg: "m", Prio: journal.PriorityInfo, Transport: journal.TransportNative, Fields: map[string]string{
			"UNIT": "a", "TS_NSEC": "1", "MTS_NSEC": "1", "SLINIT_TARGET_PID": "1", "KEPT": "1"}}
		evt.Now()
		data, err := evt.MarshalJSONL()
		if err != nil {
			t.Fatal(err)
		}
		r.handleEvent(data, credOOB(1, uid))
		want := 1
		if uid == 0 {
			want = 5
		}
		if len(sink.evts) != 2 {
			t.Fatalf("uid %d: %d entries, want 2", uid, len(sink.evts))
		}
		for i, e := range sink.evts {
			if len(e.Fields) != want || e.Fields["KEPT"] != "1" {
				t.Errorf("uid %d, socket %d: fields %v, want %d", uid, i, e.Fields, want)
			}
		}
	}
}
