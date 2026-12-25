package main

import (
	"fmt"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"

	"github.com/sunlightlinux/slinit/pkg/dbusservice"
)

// Signals go out through one goroutine, never from the caller.
//
// godbus writes a message to the bus socket in the calling goroutine,
// with no deadline. Once the bus daemon stops reading (stopped, wedged,
// swamped) the socket's send buffer fills, a couple of hundred small
// messages in, and the next write blocks until it reads again. The
// signals were sent from inside sessionMu (SessionNew, UserNew,
// PropertiesChanged from refreshActiveLocked, ...), so that one write
// held the lock, and with it every login, logout and VT switch, the
// Varlink CreateSession that exists to work without the bus among them.
//
// Now a signal is queued and the caller goes on. The queue is bounded:
// when it is full the signal is dropped and counted, as a bus daemon
// that is not reading drops nothing less for the clients behind it.
// One goroutine sends them, in the order they were queued, so a client
// sees an object's signals in the order they happened.
//
// A bus daemon stops reading us for more than being stopped: one client
// that subscribes to every signal and never reads makes dbus-daemon hold
// a copy of each for it, charged to us, and once our max_incoming_bytes
// is used up it reads from us no more. So the ordinary queue can be made
// to drop on purpose, for every client. Some signals must not be lost
// that way: a screen locker that misses Lock, or PrepareForSleep(true),
// leaves the screen unlocked across the suspend. Those go through a
// second lane (emitCritical) that is never dropped. It stays small
// without a bound because each entry is a state, keyed: Lock and Unlock
// of one session are one key, PrepareForSleep another, PrepareForShutdown
// a third. A key keeps its last two changes, enough for a client to see
// both edges of a sleep it missed, and a repeat of the latest state
// replaces it. So the lane holds at most two entries a session plus four.
//
// The sender writes the critical lane first: a Lock queued behind 1024
// ordinary signals that a slow bus takes seconds to read would come after
// the suspend it was meant to precede. A critical entry may therefore
// overtake ordinary signals queued before it (a SessionNew, a
// PropertiesChanged); no client needs those in order with Lock or
// PrepareForSleep. A PropertiesChanged that mirrors the critical signal
// (PreparingForSleep, PreparingForShutdown) goes in the same entry, right
// after it, so the two are not split.
//
// A method reply is not queued: godbus writes it from the goroutine that
// ran the method, after the method returned, so it holds none of ours.

// busSignalQueue is how many signals wait for a bus that is not reading.
// A session's login and logout make about six.
const busSignalQueue = 1024

type busSignal struct {
	path   dbus.ObjectPath
	name   string
	values []any
}

// critKeep is how many changes of one key the critical lane keeps.
const critKeep = 2

// sentTicket tells a caller whether a critical entry has been written to
// the bus socket (handed to the kernel; it says nothing of the daemon
// having read it).
type sentTicket struct {
	done chan struct{}
	ok   bool // valid once done is closed
}

func newTicket() *sentTicket { return &sentTicket{done: make(chan struct{})} }

func (t *sentTicket) finish(ok bool) {
	t.ok = ok
	close(t.done)
}

// wait reports whether the entry was written within d. A nil ticket (no
// bus) is never written.
func (t *sentTicket) wait(d time.Duration) bool {
	if t == nil {
		return false
	}
	// Already written: say so whatever d is. A zero timer is ready at
	// once and would race the sender in the select below.
	select {
	case <-t.done:
		return t.ok
	default:
	}
	if d <= 0 {
		return false
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-t.done:
		return t.ok
	case <-timer.C:
		return false
	}
}

// critEntry is one state change of a key: its signals, sent together.
type critEntry struct {
	key    string
	state  bool
	sigs   []busSignal
	ticket *sentTicket
}

// busEmitter is the queue and its sender.
type busEmitter struct {
	send func(path dbus.ObjectPath, name string, values ...any) error
	q    chan busSignal
	done chan struct{}

	// The critical lane: entries in the order their keys changed.
	critMu sync.Mutex
	crit   []*critEntry
	wake   chan struct{} // one pending wake-up for the sender

	// closeMu keeps emit from sending on q once close has closed it.
	closeMu sync.RWMutex
	closed  bool

	dropped atomic.Uint64 // dropped since start
	burst   atomic.Uint64 // dropped since the last one went out
	logf    func(format string, args ...any)
}

// newBusEmitter starts a sender; logf nil logs to stderr.
func newBusEmitter(send func(dbus.ObjectPath, string, ...any) error, size int, logf func(string, ...any)) *busEmitter {
	if logf == nil {
		logf = func(format string, args ...any) {
			fmt.Fprintf(os.Stderr, "slinit-logind: "+format+"\n", args...)
		}
	}
	e := &busEmitter{
		send: send,
		q:    make(chan busSignal, size),
		done: make(chan struct{}),
		wake: make(chan struct{}, 1),
		logf: logf,
	}
	go e.run()
	return e
}

// emit queues a signal and reports whether it was; it never blocks.
func (e *busEmitter) emit(path dbus.ObjectPath, name string, values ...any) bool {
	e.closeMu.RLock()
	defer e.closeMu.RUnlock()
	if e.closed {
		return false
	}
	select {
	case e.q <- busSignal{path, name, values}:
		return true
	default:
	}
	e.dropped.Add(1)
	if e.burst.Add(1) == 1 {
		e.logf("the bus is not reading: dropping D-Bus signals (%s first)", name)
	}
	return false
}

// emitCritical queues sigs, the signals of key changing to state, on the
// lane that is never dropped; it never blocks. The ticket says when they
// have been written; it is nil once the emitter is closed.
func (e *busEmitter) emitCritical(key string, state bool, sigs ...busSignal) *sentTicket {
	e.closeMu.RLock()
	defer e.closeMu.RUnlock()
	if e.closed {
		return nil
	}
	e.critMu.Lock()
	var mine []int
	for i, c := range e.crit {
		if c.key == key {
			mine = append(mine, i)
		}
	}
	var t *sentTicket
	switch {
	case len(mine) > 0 && e.crit[mine[len(mine)-1]].state == state:
		// The same state again: the newer signals take its place, and
		// whoever waits for the older one waits for these.
		last := e.crit[mine[len(mine)-1]]
		last.sigs = sigs
		t = last.ticket
	default:
		if len(mine) >= critKeep {
			old := e.crit[mine[0]]
			e.crit = append(e.crit[:mine[0]], e.crit[mine[0]+1:]...)
			old.ticket.finish(false)
		}
		t = newTicket()
		e.crit = append(e.crit, &critEntry{key: key, state: state, sigs: sigs, ticket: t})
	}
	e.critMu.Unlock()
	select {
	case e.wake <- struct{}{}:
	default:
	}
	return t
}

// forget drops what the critical lane holds for key: the object it was
// about is gone, and with it whoever listened on it.
func (e *busEmitter) forget(key string) {
	e.critMu.Lock()
	defer e.critMu.Unlock()
	kept := e.crit[:0]
	for _, c := range e.crit {
		if c.key == key {
			c.ticket.finish(false)
			continue
		}
		kept = append(kept, c)
	}
	clear(e.crit[len(kept):])
	e.crit = kept
}

// popCrit takes the oldest critical entry.
func (e *busEmitter) popCrit() *critEntry {
	e.critMu.Lock()
	defer e.critMu.Unlock()
	if len(e.crit) == 0 {
		return nil
	}
	c := e.crit[0]
	e.crit[0] = nil
	e.crit = e.crit[1:]
	return c
}

func (e *busEmitter) run() {
	defer close(e.done)
	failing := false
	sendOne := func(s busSignal) bool {
		err := e.send(s.path, s.name, s.values...)
		if err != nil {
			if !failing {
				e.logf("emitting %s: %v", s.name, err)
			}
			failing = true
			return false
		}
		failing = false
		if n := e.burst.Swap(0); n > 0 {
			e.logf("the bus is reading again: %d D-Bus signals were dropped (%d since start)", n, e.dropped.Load())
		}
		return true
	}
	sendCrit := func(c *critEntry) {
		ok := true
		for _, s := range c.sigs {
			ok = sendOne(s) && ok
		}
		c.ticket.finish(ok)
	}
	for {
		// The critical lane first, after every signal.
		if c := e.popCrit(); c != nil {
			sendCrit(c)
			continue
		}
		select {
		case s, open := <-e.q:
			if !open {
				// Closed and the ordinary queue drained; emitCritical
				// takes nothing more either.
				for c := e.popCrit(); c != nil; c = e.popCrit() {
					sendCrit(c)
				}
				return
			}
			sendOne(s)
		case <-e.wake:
		}
	}
}

// close stops taking signals and waits for the queued ones to be sent.
func (e *busEmitter) close() {
	e.closeWithin(-1)
}

// closeWithin is close that waits at most d (d < 0: for as long as it
// takes) and reports whether everything queued was written.
func (e *busEmitter) closeWithin(d time.Duration) bool {
	e.closeMu.Lock()
	if !e.closed {
		e.closed = true
		close(e.q)
	}
	e.closeMu.Unlock()
	if d < 0 {
		<-e.done
		return true
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-e.done:
		return true
	case <-timer.C:
		return false
	}
}

// emit queues a signal on the manager's bus connection.
func (m *manager) emit(path dbus.ObjectPath, name string, values ...any) bool {
	return m.signals().emit(path, name, values...)
}

// emitCritical queues signals that must not be dropped; see busEmitter.
func (m *manager) emitCritical(key string, state bool, sigs ...busSignal) *sentTicket {
	return m.signals().emitCritical(key, state, sigs...)
}

// signals is the manager's queue, made on first use: m.conn is set by
// then, by main or by a test.
func (m *manager) signals() *busEmitter {
	m.emitOnce.Do(func() {
		conn := m.conn
		m.emitter = newBusEmitter(conn.Emit, busSignalQueue, nil)
	})
	return m.emitter
}

// droppedSignals is how many signals the queue had no room for.
func (m *manager) droppedSignals() uint64 {
	return m.signals().dropped.Load()
}

// busProps is an exported property table whose PropertiesChanged go
// through the manager's queue. godbus's prop.Properties emits them
// itself, from the setter, so the table is handed to godbus with every
// emitting property marked EmitFalse and the real kind kept here.
type busProps struct {
	m     *manager
	path  dbus.ObjectPath
	props *prop.Properties
	emits map[string]map[string]prop.EmitType

	// mu makes a write and its signal one step, so two writers of a
	// property queue their signals in the order the values were set, and
	// keeps readers from what store does in between.
	mu sync.RWMutex
}

// store is prop.Properties.SetMust, with a list put in an array of its
// own. godbus writes one that is no longer than the last into the same
// array, which the values it has handed out share, and those are encoded
// later: a signal in the queue, an answer to Get. Called with b.mu held,
// which readers wait for: the list is empty for a moment.
func (b *busProps) store(iface, name string, v any) {
	if t := reflect.TypeOf(v); t.Kind() == reflect.Slice {
		b.props.SetMust(iface, name, reflect.MakeSlice(t, 0, 0).Interface())
	}
	b.props.SetMust(iface, name, v)
}

// exportProps is prop.Export with the signals queued. The calls are answered
// by what handler returns, which reads the properties through busProps and so
// under its lock; with a nil one, by the busProps itself.
func (m *manager) exportProps(path dbus.ObjectPath, spec prop.Map, handler func(*busProps) any) (*busProps, error) {
	emits := make(map[string]map[string]prop.EmitType, len(spec))
	quiet := make(prop.Map, len(spec))
	for iface, props := range spec {
		emits[iface] = make(map[string]prop.EmitType, len(props))
		quiet[iface] = make(map[string]*prop.Prop, len(props))
		for name, p := range props {
			emits[iface][name] = p.Emit
			q := *p
			if q.Emit == prop.EmitTrue || q.Emit == prop.EmitInvalidates {
				q.Emit = prop.EmitFalse
			}
			quiet[iface][name] = &q
		}
	}
	b := &busProps{m: m, path: path, emits: emits}
	if _, err := dbusservice.ExportProps(m.conn, path, quiet, func(p *prop.Properties) any {
		b.props = p
		if handler == nil {
			return b
		}
		return handler(b)
	}); err != nil {
		return nil, err
	}
	return b, nil
}

// changed queues the signal for a property godbus has just stored.
// Called with b.mu held.
func (b *busProps) changed(iface, name string) {
	switch b.emits[iface][name] {
	case prop.EmitTrue:
		v, err := b.props.Get(iface, name)
		if err != nil {
			return
		}
		b.m.emit(b.path, "org.freedesktop.DBus.Properties.PropertiesChanged",
			iface, map[string]dbus.Variant{name: v}, []string{})
	case prop.EmitInvalidates:
		b.m.emit(b.path, "org.freedesktop.DBus.Properties.PropertiesChanged",
			iface, map[string]dbus.Variant{}, []string{name})
	}
}

// SetMust is prop.Properties.SetMust.
func (b *busProps) SetMust(iface, name string, v any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.store(iface, name, v)
	b.changed(iface, name)
}

// setIfChanged writes the property only when its value differs; see
// setPropIfChanged.
func (b *busProps) setIfChanged(iface, name string, v any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if reflect.DeepEqual(b.props.GetMust(iface, name), v) {
		return
	}
	b.store(iface, name, v)
	b.changed(iface, name)
}

// GetMust is prop.Properties.GetMust.
func (b *busProps) GetMust(iface, name string) any {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.props.GetMust(iface, name)
}

// Get, GetAll and Set are the org.freedesktop.DBus.Properties methods.
func (b *busProps) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	v, err := b.props.Get(iface, name)
	return v, dbusservice.PropError(err, iface, name)
}

func (b *busProps) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	all, err := b.props.GetAll(iface)
	return all, dbusservice.PropError(err, iface, "")
}

func (b *busProps) Set(iface, name string, v dbus.Variant) *dbus.Error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.props.Set(iface, name, v); err != nil {
		return dbusservice.PropError(err, iface, name)
	}
	b.changed(iface, name)
	return nil
}

// Introspection is prop.Properties.Introspection with each property's
// EmitsChangedSignal as it is emitted, not as godbus was told.
func (b *busProps) Introspection(iface string) []introspect.Property {
	out := b.props.Introspection(iface)
	for i := range out {
		kind, ok := b.emits[iface][out[i].Name]
		if !ok {
			continue
		}
		for j := range out[i].Annotations {
			if out[i].Annotations[j].Name == "org.freedesktop.DBus.Property.EmitsChangedSignal" {
				out[i].Annotations[j].Value = kind.String()
			}
		}
	}
	return out
}
