package journald

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
	"github.com/sunlightlinux/slinit/internal/unixsock"
	"github.com/sunlightlinux/slinit/pkg/journal"
)

// The stdout socket: a client connects, sends seven header lines, and from
// then on each line is an entry (journald-stream.c). A connection is kept
// for as long as the client likes, as the stdout of a daemon is, so an
// idle one costs a goroutine and a few KiB, and one user can have only so
// many.
const (
	streamsPerUID  = 32
	streamsNonRoot = 256 // so that root always finds room
	streamsMax     = 512

	streamLineMax   = 48 << 10 // systemd's LineMax= default
	streamHeaderMax = 255      // a header line: a unit's name
	streamReadSize  = 4 << 10

	// streamOverDelay is the pause after a read with lines past the rate
	// limit: 32 connections of what is all dropped are no load then. Their
	// writers wait a little when the socket is full.
	streamOverDelay = time.Millisecond
)

// StreamServer serves the stdout socket.
type StreamServer struct {
	c   *Clients
	ln  *net.UnixListener
	own ownedSocket

	mu      sync.Mutex
	stopped bool
	stopCh  chan struct{}
	conns   map[*net.UnixConn]uint32 // the uid that connected
	perUID  map[uint32]int
	wg      sync.WaitGroup

	closer  unixsock.FDCloser // for what clients attach
	refuser unixsock.Refuser
}

// NewStreamServer binds path as the stdout socket. It is inactive until
// Run.
func NewStreamServer(path string, c *Clients) (*StreamServer, error) {
	if err := claimSocket("unix", path); err != nil {
		return nil, fmt.Errorf("journald: %w", err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("journald: %w", err)
	}
	ln.SetUnlinkOnClose(false) // see ownedSocket.remove
	unixsock.RefuseFDs(ln)
	own, err := ownSocket(path)
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("journald: %w", err)
	}
	return &StreamServer{c: c, ln: ln, own: own, stopCh: make(chan struct{}), conns: map[*net.UnixConn]uint32{}, perUID: map[uint32]int{}}, nil
}

// Run accepts clients in the background until Stop.
func (s *StreamServer) Run() {
	s.wg.Add(1)
	crashguard.Go("journald.StreamServer", func() {
		defer s.wg.Done()
		failing := false
		for {
			conn, err := s.ln.AcceptUnix()
			if unixsock.Ended(err) {
				return // Stop
			}
			if err != nil {
				// Out of descriptors, say.
				if !failing {
					failing = true
					fmt.Fprintf(os.Stderr, "slinit-journald: %s: %v; trying again\n", s.own.path, err)
				}
				time.Sleep(journal.ReadRetryDelay)
				continue
			}
			failing = false
			s.admit(conn)
		}
	})
}

// Stop closes the socket and every connection, once what was read of them
// is stored. It does not wait long: a connection may hold messages whose
// descriptors take their time to close.
func (s *StreamServer) Stop() error {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil
	}
	s.stopped = true
	close(s.stopCh)
	past := time.Unix(1, 0)
	for conn := range s.conns {
		_ = conn.SetReadDeadline(past) // its reader ends, and closes it
	}
	s.mu.Unlock()
	s.own.remove()
	_ = s.ln.SetDeadline(past)
	if !unixsock.CloseWithin(s.ln, s.wg.Wait, receiverStopWait) {
		return fmt.Errorf("journald: %s is not closed yet, going on", s.own.path)
	}
	return nil
}

// admit serves conn, or closes it when its user has too many.
func (s *StreamServer) admit(conn *net.UnixConn) {
	uc, err := passPeerCred(conn)
	if err != nil || !s.enter(conn, uc.Uid) {
		s.refuser.Close(conn, s.stopCh)
		return
	}
	crashguard.Go("journald.stream", func() {
		defer s.wg.Done()
		(&stream{s: s, conn: conn, peer: *uc, uc: *uc}).serve()
		// It counts until it is closed.
		unixsock.CloseConnFunc(conn, func() { s.leave(conn, uc.Uid) })
	})
}

// enter counts a connection of uid, unless there are too many.
func (s *StreamServer) enter(conn *net.UnixConn, uid uint32) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	limited := uid != 0 && (s.perUID[uid] >= streamsPerUID || len(s.conns)-s.perUID[0] >= streamsNonRoot)
	if s.stopped || limited || len(s.conns) >= streamsMax {
		return false
	}
	s.conns[conn] = uid
	s.perUID[uid]++
	s.wg.Add(1)
	return true
}

func (s *StreamServer) leave(conn *net.UnixConn, uid uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.conns, conn)
	if s.perUID[uid]--; s.perUID[uid] == 0 {
		delete(s.perUID, uid)
	}
}

// passPeerCred returns who connected, and asks for the sender of all that
// comes: the process that connected most often starts another one with the
// connection as its stdout.
func passPeerCred(conn *net.UnixConn) (uc *unix.Ucred, err error) {
	rc, err := conn.SyscallConn()
	if err != nil {
		return nil, err
	}
	if cerr := rc.Control(func(fd uintptr) {
		uc, err = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err == nil {
			err = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_PASSCRED, 1)
			journal.PassSenderPidfd(int(fd))
		}
	}); cerr != nil {
		return nil, cerr
	}
	return uc, err
}

// stream is one connection.
type stream struct {
	s    *StreamServer
	conn *net.UnixConn
	peer unix.Ucred // who connected
	uc   unix.Ucred // who sent what is read now
	oob  []byte     // what came with it
	from *sender    // the same, once a line of it is stored
	over bool       // the last line was past the rate limit
	slow bool       // one of this read was

	header      int // header lines read
	ident, unit string
	prio        journal.Priority
	facility    int
	levelPrefix bool
}

const streamHeaderLines = 7

func (t *stream) serve() {
	raw, err := t.conn.SyscallConn()
	if err != nil {
		return
	}
	reader := unixsock.Reader{Closer: &t.s.closer, BusyOOB: journal.SenderBusyOOB}
	defer reader.Release()
	var pending []byte
	buf := make([]byte, streamReadSize)
	oob := make([]byte, journal.SenderOOBSize)
	for {
		n, oobn, _, err := reader.Recv(raw, buf, oob)
		var ok bool
		pending, ok = t.received(pending, buf[:n], oob[:oobn])
		journal.CloseSentFDs(oob[:oobn], &t.s.closer)
		if !ok {
			return
		}
		if t.slow {
			t.slow = false
			time.Sleep(streamOverDelay)
		}
		if err != nil || n == 0 {
			if len(pending) > 0 {
				t.endPending(pending)
			}
			return
		}
	}
}

// received takes what one read returned, after pending, the start of a line
// from before it, and returns the start of the next one.
func (t *stream) received(pending, data, oob []byte) ([]byte, bool) {
	if len(data) == 0 {
		return pending, true
	}
	// Without a pid, but for a client in a PID namespace of its own, the
	// message was sent before the socket asked for credentials.
	uc := scmUcred(oob)
	if uc != nil && (uc.Pid != 0 || t.peer.Pid == 0) && *uc != t.uc {
		// A line another process began is its own.
		if len(pending) > 0 && !t.endPending(pending) {
			return nil, false
		}
		pending, t.uc = nil, *uc
	}
	t.oob, t.from = oob, nil
	return t.scan(append(pending, data...))
}

// endPending takes the start of a line whose end does not come. What was
// sent with it is gone, and without it nothing tells whether the pid is
// still the writer's: the entry has the ids alone.
func (t *stream) endPending(p []byte) bool {
	t.from = &sender{uc: t.uc}
	return t.line(p, false)
}

// scan takes the whole lines off data and returns what is left; false when
// the client does not speak the protocol.
func (t *stream) scan(data []byte) ([]byte, bool) {
	for {
		if t.over { // so are the others of this read: not one by one
			t.over, t.slow = false, true
			if i := bytes.LastIndexAny(data, "\n\x00"); i >= 0 {
				t.s.c.deny(t.uc.Uid, bytes.Count(data[:i+1], []byte{'\n'})+bytes.Count(data[:i+1], []byte{0}))
				data = data[i+1:]
			}
		}
		most := streamLineMax
		if t.header < streamHeaderLines {
			most = streamHeaderMax
		}
		end := bytes.IndexAny(data[:min(len(data), most)], "\n\x00")
		skip := 1
		if end < 0 {
			if len(data) < most {
				break
			}
			end, skip = most, 0
		}
		if !t.line(data[:end], skip == 1 && data[end] == '\n') {
			return nil, false
		}
		data = data[end+skip:]
	}
	if len(data) == 0 {
		return nil, true // an idle connection keeps no buffer
	}
	return bytes.Clone(data), true
}

// line takes one line; newline tells that it ended with one, as each of
// the header must.
func (t *stream) line(p []byte, newline bool) bool {
	if t.header < streamHeaderLines {
		t.header++
		return newline && t.headerLine(t.header, strings.TrimSpace(string(p)))
	}
	prio := t.prio
	if t.levelPrefix && len(p) >= 3 && p[0] == '<' && p[1] >= '0' && p[1] <= '7' && p[2] == '>' {
		prio, p = journal.Priority(p[1]-'0'), p[3:]
	}
	// An empty line is no entry, and counts as one: reading it is work too.
	if t.over = !t.s.c.allow(t.uc.Uid); t.over || len(p) == 0 {
		return true
	}
	evt := &journal.Event{
		Msg: string(p), Prio: prio, SyslogIdentifier: t.ident, Unit: t.unit, Transport: journal.TransportStdout,
	}
	if t.facility != 0 {
		evt.Fields = map[string]string{"SYSLOG_FACILITY": strconv.Itoa(t.facility)}
	}
	if t.from == nil {
		from := newSender(t.uc, t.oob)
		t.from = &from
	}
	t.s.c.store(evt, t.from)
	return true
}

// headerLine takes header line n, from 1.
func (t *stream) headerLine(n int, v string) bool {
	switch n {
	case 1:
		t.ident = v
	case 2:
		// The service, which root alone may name: both the one who
		// connected and the writer, who may have been given the socket.
		if name := strings.TrimSuffix(v, ".service"); t.peer.Uid == 0 && t.uc.Uid == 0 && streamUnitName(name) {
			t.unit = name
		}
	case 3:
		p, err := strconv.ParseUint(v, 10, 16)
		if err != nil || p > 999 {
			return false
		}
		t.prio, t.facility = journal.Priority(p&7), int(p>>3)
	case 4:
		on, ok := streamBool(v)
		t.levelPrefix = on
		return ok
	default: // forward to syslog, kmsg, the console: not done here
		_, ok := streamBool(v)
		return ok
	}
	return true
}

func streamUnitName(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '/' })
}

func streamBool(v string) (on, ok bool) {
	switch strings.ToLower(v) {
	case "1", "yes", "y", "true", "t", "on":
		return true, true
	case "0", "no", "n", "false", "f", "off":
		return false, true
	}
	return false, false
}
