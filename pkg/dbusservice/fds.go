package dbusservice

import (
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/unixsock"
)

// CloseReceivedFDs returns the options that make a connection close the
// file descriptors it receives. godbus turns each descriptor a message
// carries into a dbus.UnixFD and never closes it, whether a method takes
// it, ignores it or is refused, so any local user could fill a daemon's
// descriptor table by sending some with any call. Once the table was
// full godbus dropped the bus connection, and the daemon stayed up with
// no name on the bus. sd-bus frees a message's descriptors with the
// message; this does the same.
//
// The descriptors of a method call stay open until its reply or error is
// sent, which godbus does once the method has returned, so a method may
// use them during the call; one that keeps a descriptor beyond the call
// must duplicate it, and none may close one. A call that wants no reply,
// or that reuses the serial of one still in flight, never sees its
// descriptors: they are closed on arrival and its arguments dropped, so
// it is refused, and the descriptors of the call it collided with stay
// open until both are answered. Descriptors in signals and replies are closed on
// arrival, but for those in the reply ConnectionCredentials waits for.
//
// A descriptor the message counts but its body does not name is closed
// by nothing: godbus does not hand it over at all.
//
// The options also close the descriptors a daemon sends, those it has
// named with CloseWhenSent, once the message carrying them is written.
//
// They also route the calls the connection receives (objects), so that
// objects can be exported while it answers.
func CloseReceivedFDs() []dbus.ConnOption { return closeReceivedFDs(nil) }

func closeReceivedFDs(calls *CallTracker) []dbus.ConnOption {
	devNull() // now, while it can be had: see nullFD
	c := &fdCloser{
		pending: map[callKey]*pendingCall{},
		used:    map[uint32]bool{0: true},
		next:    1,
		carried: map[uint32][]int{},
		inbound: map[uint32]int{},
		calls:   calls,
		answers: map[uint32]bool{},
	}
	return []dbus.ConnOption{
		func(conn *dbus.Conn) error {
			o := objectsOf(conn)
			o.fds = c
			return dbus.WithIncomingInterceptor(func(msg *dbus.Message) {
				c.incoming(msg)
				if msg.Type == dbus.TypeMethodCall {
					o.route(msg)
				}
			})(conn)
		},
		dbus.WithOutgoingInterceptor(c.outgoing),
		dbus.WithSerialGenerator(c),
	}
}

type callKey struct {
	sender string
	serial uint32
}

// pendingCall is a call in flight under one key: the first call's
// descriptors, and how many calls with that key still await an answer.
// The peer chooses its serials, so a second call can reuse the key of
// one still running; its answer must not close the first call's
// descriptors while that call's method may still be using them.
type pendingCall struct {
	fds []int
	n   int
	// tracked is how many of them calls counts.
	tracked int
}

type fdCloser struct {
	received unixsock.FDCloser // closes what senders attached

	mu      sync.Mutex
	pending map[callKey]*pendingCall // every call awaiting its answer

	// The connection's serials (it is its dbus.SerialGenerator), which
	// is how it learns that a message has been written: see RetireSerial.
	used    map[uint32]bool
	next    uint32
	carried map[uint32][]int // CloseWhenSent descriptors, by the serial of the message carrying them
	inbound map[uint32]int   // RetireSerial calls due from the reader, by serial

	wanted []*wantedReply // calls whose reply's descriptors are taken

	calls   *CallTracker    // nil without one
	answers map[uint32]bool // the serials of answers to calls it counts
}

// incoming runs on godbus's reader goroutine, before the message is
// dispatched.
func (c *fdCloser) incoming(msg *dbus.Message) {
	fds := collectFDs(reflect.ValueOf(msg.Body), nil)
	if msg.Type == dbus.TypeMethodReply || msg.Type == dbus.TypeError {
		// godbus retires the serial a reply names as soon as this
		// returns, whether or not we ever used it: see RetireSerial.
		if serial, ok := msg.Headers[dbus.FieldReplySerial].Value().(uint32); ok {
			c.mu.Lock()
			c.inbound[serial]++
			for _, w := range c.wanted {
				if w.serial == serial && msg.Type == dbus.TypeMethodReply {
					w.fds = append(w.fds, fds...)
					fds = nil
				}
			}
			c.mu.Unlock()
		}
	}
	if msg.Type == dbus.TypeMethodCall && msg.Flags&dbus.FlagNoReplyExpected == 0 {
		sender, _ := msg.Headers[dbus.FieldSender].Value().(string)
		k := callKey{sender, msg.Serial()}
		tracked := 0
		if member, _ := msg.Headers[dbus.FieldMember].Value().(string); c.calls.add(member) {
			tracked = 1
		}
		c.mu.Lock()
		p := c.pending[k]
		if p == nil {
			c.pending[k] = &pendingCall{fds: fds, n: 1, tracked: tracked}
			c.mu.Unlock()
			return
		}
		p.tracked += tracked
		// A key already in flight: count the call, so the first one's
		// descriptors outlive both answers, and refuse its own.
		p.n++
		c.mu.Unlock()
		if len(fds) > 0 {
			c.closeReceived(fds)
			msg.Body = nil
		}
		return
	}
	if len(fds) == 0 {
		return
	}
	c.closeReceived(fds)
	if msg.Type != dbus.TypeSignal {
		msg.Body = nil
	}
}

// outgoing closes a call's descriptors once every call under its key has
// been answered, and notes which CloseWhenSent descriptors the message
// carries.
func (c *fdCloser) outgoing(msg *dbus.Message) {
	if msg.Type == dbus.TypeMethodCall {
		c.mu.Lock()
		for _, w := range c.wanted {
			if w.msg == msg {
				w.serial = msg.Serial()
			}
		}
		c.mu.Unlock()
	}
	if msg.Type != dbus.TypeMethodCall && unsent.n.Load() > 0 {
		// A call's serial is retired by its reply, not by the send.
		if fds := unsent.claim(collectFDs(reflect.ValueOf(msg.Body), nil)); len(fds) > 0 {
			c.mu.Lock()
			c.carried[msg.Serial()] = append(c.carried[msg.Serial()], fds...)
			c.mu.Unlock()
		}
	}
	if msg.Type != dbus.TypeMethodReply && msg.Type != dbus.TypeError {
		return
	}
	serial, _ := msg.Headers[dbus.FieldReplySerial].Value().(uint32)
	dest, _ := msg.Headers[dbus.FieldDestination].Value().(string)
	k := callKey{dest, serial}
	c.mu.Lock()
	p := c.pending[k]
	if p == nil {
		c.mu.Unlock()
		return
	}
	p.n--
	if p.tracked > 0 {
		p.tracked--
		c.answers[msg.Serial()] = true
	}
	if p.n > 0 {
		c.mu.Unlock()
		return
	}
	delete(c.pending, k)
	c.mu.Unlock()
	c.closeReceived(p.fds)
}

// closeReceived closes descriptors other processes sent, in the background.
// It waits while too many closes are under way.
func (c *fdCloser) closeReceived(fds []int) {
	for _, fd := range fds {
		c.received.WaitForRoom()
		c.received.CloseFD(fd)
	}
}

var (
	unixFDType  = reflect.TypeOf(dbus.UnixFD(0))
	variantType = reflect.TypeOf(dbus.Variant{})
)

// collectFDs appends every descriptor in v, at any depth, to fds; a
// descriptor named twice is listed once. It goes where godbus's encoder
// goes: slices, arrays, maps, variants, pointers and a struct's fields.
func collectFDs(v reflect.Value, fds []int) []int {
	switch {
	case !v.IsValid():
	case v.Type() == unixFDType:
		fd := int(v.Int())
		for _, have := range fds {
			if have == fd {
				return fds
			}
		}
		fds = append(fds, fd)
	case v.Type() == variantType:
		fds = collectFDs(reflect.ValueOf(v.Interface().(dbus.Variant).Value()), fds)
	default:
		switch v.Kind() {
		case reflect.Interface, reflect.Ptr:
			fds = collectFDs(v.Elem(), fds)
		case reflect.Struct:
			// The fields godbus encodes: exported, not tagged out.
			for i := 0; i < v.NumField(); i++ {
				if f := v.Type().Field(i); f.PkgPath == "" && f.Tag.Get("dbus") != "-" {
					fds = collectFDs(v.Field(i), fds)
				}
			}
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				fds = collectFDs(v.Index(i), fds)
			}
		case reflect.Map:
			it := v.MapRange()
			for it.Next() {
				fds = collectFDs(it.Key(), fds)
				fds = collectFDs(it.Value(), fds)
			}
		}
	}
	return fds
}

func closeFDs(fds []int) {
	for _, fd := range fds {
		_ = unix.Close(fd)
	}
}

// GetSerial implements dbus.SerialGenerator, as godbus's own does,
// but for a serial under which descriptors wait to be sent: the peer
// can have had it retired (RetireSerial), and two messages under one
// serial would have their descriptors closed by the first written.
func (c *fdCloser) GetSerial() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.next
	for c.used[n] || c.carried[n] != nil || c.answers[n] {
		n++
	}
	c.used[n] = true
	c.next = n + 1
	return n
}

// RetireSerial implements dbus.SerialGenerator. godbus calls it for a
// reply, an error or a signal when the write has returned, sent or
// failed, and when the connection was closed before it — the only word
// it gives that a message is out — so the descriptors the message
// carried are closed here.
//
// It also calls it, from the reader, with the serial any incoming reply
// names, which a peer chooses. Such a call must not close what a message
// still waiting to be written carries, so the reader's calls are counted
// on the way in (incoming) and taken off here: of the calls for one
// serial, as many as the reader owes are let pass, and the descriptors
// go on the one after, by when the sender's own has been made too.
func (c *fdCloser) RetireSerial(serial uint32) {
	c.mu.Lock()
	delete(c.used, serial)
	if n := c.inbound[serial]; n > 0 {
		if n == 1 {
			delete(c.inbound, serial)
		} else {
			c.inbound[serial] = n - 1
		}
		c.mu.Unlock()
		return
	}
	fds := c.carried[serial]
	delete(c.carried, serial)
	answered := c.answers[serial]
	delete(c.answers, serial)
	c.mu.Unlock()
	if answered {
		c.calls.done()
	}
	closeFDs(fds)
	unsent.open.Add(-int64(len(fds)))
}

// unsent holds the CloseWhenSent descriptors no message has picked up
// yet. One table for every connection: a number names one descriptor,
// whichever connection it leaves by.
var unsent = unsentTable{m: map[int]*unsentFD{}}

type unsentTable struct {
	mu sync.Mutex
	m  map[int]*unsentFD
	// open counts the CloseWhenSent descriptors not closed yet, those
	// here and those a message has picked up and still carries. It
	// grows under mu only (CloseWhenSent's limit).
	open atomic.Int64
	n    atomic.Int64 // len(m), for outgoing to skip the walk when empty
}

type unsentFD struct {
	timer  *time.Timer
	nulled bool
}

// claim takes those of fds that are in the table out of it, for the
// message that carries them. Nothing closes a descriptor but under mu
// and while it is in the table, so a claimed one is the claimer's.
func (t *unsentTable) claim(fds []int) []int {
	if len(fds) == 0 {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	var mine []int
	for _, fd := range fds {
		if u := t.m[fd]; u != nil {
			u.timer.Stop()
			t.drop(fd)
			mine = append(mine, fd)
		}
	}
	return mine
}

// expire is u's timer: first /dev/null in the descriptor's place, then
// the close.
func (t *unsentTable) expire(fd int, u *unsentFD, grace time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m[fd] != u {
		return
	}
	if null := devNull(); !u.nulled && null >= 0 && unix.Dup3(null, fd, unix.O_CLOEXEC) == nil {
		u.nulled = true
		u.timer = time.AfterFunc(grace, func() { t.expire(fd, u, grace) })
		return
	}
	t.drop(fd)
	_ = unix.Close(fd)
	t.open.Add(-1)
}

// drop forgets fd; t.mu is held.
func (t *unsentTable) drop(fd int) {
	delete(t.m, fd)
	t.n.Store(int64(len(t.m)))
}

// nullFD is /dev/null, kept open to put in an unsent descriptor's
// place. CloseReceivedFDs opens it, at a daemon's start, when the
// descriptor table has room and the answer is not yet needed. A failure
// is not kept: opened on first need and remembered, one failure — the
// table full, which is when it matters — would have left every later
// unsent descriptor to a plain close, its number free for another file.
var nullFD = struct {
	mu sync.Mutex
	fd int
}{fd: -1}

// openDevNull opens /dev/null; a variable for the tests.
var openDevNull = func() (int, error) {
	return unix.Open("/dev/null", unix.O_RDWR|unix.O_CLOEXEC, 0)
}

// devNull returns nullFD, opening it if it is not open; -1 if it cannot
// be opened now.
func devNull() int {
	nullFD.mu.Lock()
	defer nullFD.mu.Unlock()
	if nullFD.fd < 0 {
		if fd, err := openDevNull(); err == nil {
			nullFD.fd = fd
		}
	}
	return nullFD.fd
}

// CloseWhenSent makes fd, which the caller gives up, the property of
// the message it is about to be sent in: a method's reply, or a signal,
// on a connection made with CloseReceivedFDs. It is closed when that
// message has been written, or has failed, or the connection is closed;
// until then it stays open and stays the same file, however long the
// write waits.
//
// godbus reads a dbus.UnixFD's number when it writes the message, which
// is after the method has returned and can be long after: every write
// takes its turn behind the one before, and a bus daemon that does not
// read holds them all. A descriptor closed meanwhile has its number
// given to the next file opened, and the message then carries that file
// to the peer. Hence no closing by the clock.
//
// A descriptor no message picks up — the caller wanted no reply, the
// method failed after all — would stay open for ever, so after grace it
// is replaced by /dev/null, which lets go of the file while the number
// stays taken, and after grace again it is closed. A message that picks
// it up in between carries /dev/null; one that did so later than that
// would carry whatever has the number by then, which takes a method
// that has returned and whose reply godbus has still not begun to send
// two graces later.
//
// With limit above 0, at most that many descriptors wait at a time, in
// the whole process, counted and admitted in one step: past it
// ErrTooManyUnsent is returned and fd is left with the caller, to close
// and to refuse the call with. A reply is written within microseconds
// of its method returning, so they pile up only behind a bus daemon
// that has stopped reading, and there a caller that goes on calling
// would add a descriptor and a waiting goroutine each time, up to the
// daemon's descriptor limit.
func CloseWhenSent(fd int, grace time.Duration, limit int) error {
	u := &unsentFD{}
	unsent.mu.Lock()
	defer unsent.mu.Unlock()
	if unsent.m[fd] == nil {
		if limit > 0 && unsent.open.Load() >= int64(limit) {
			return ErrTooManyUnsent
		}
		unsent.open.Add(1)
	}
	unsent.m[fd] = u
	unsent.n.Store(int64(len(unsent.m)))
	u.timer = time.AfterFunc(grace, func() { unsent.expire(fd, u, grace) })
	return nil
}

// ErrTooManyUnsent is CloseWhenSent's refusal at its limit.
var ErrTooManyUnsent = errors.New("too many file descriptors are waiting to be sent on the bus")

// CloseUnsent closes fd now if no message has picked it up, for a
// method that fails after CloseWhenSent.
func CloseUnsent(fd int) {
	unsent.mu.Lock()
	defer unsent.mu.Unlock()
	if u := unsent.m[fd]; u != nil {
		u.timer.Stop()
		unsent.drop(fd)
		_ = unix.Close(fd)
		unsent.open.Add(-1)
	}
}
