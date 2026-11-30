package main

import (
	"fmt"
	"os"
	"reflect"
	"sync"
	"sync/atomic"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/introspect"
	"github.com/godbus/dbus/v5/prop"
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

// busEmitter is the queue and its sender.
type busEmitter struct {
	send func(path dbus.ObjectPath, name string, values ...any) error
	q    chan busSignal
	done chan struct{}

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

func (e *busEmitter) run() {
	defer close(e.done)
	failing := false
	for s := range e.q {
		err := e.send(s.path, s.name, s.values...)
		if err != nil {
			if !failing {
				e.logf("emitting %s: %v", s.name, err)
			}
			failing = true
			continue
		}
		failing = false
		if n := e.burst.Swap(0); n > 0 {
			e.logf("the bus is reading again: %d D-Bus signals were dropped (%d since start)", n, e.dropped.Load())
		}
	}
}

// close stops taking signals and waits for the queued ones to be sent.
func (e *busEmitter) close() {
	e.closeMu.Lock()
	if !e.closed {
		e.closed = true
		close(e.q)
	}
	e.closeMu.Unlock()
	<-e.done
}

// emit queues a signal on the manager's bus connection.
func (m *manager) emit(path dbus.ObjectPath, name string, values ...any) bool {
	return m.signals().emit(path, name, values...)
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
	// property queue their signals in the order the values were set.
	mu sync.Mutex
}

// exportProps is prop.Export with the signals queued.
func (m *manager) exportProps(path dbus.ObjectPath, spec prop.Map) (*busProps, error) {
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
	props, err := prop.Export(m.conn, path, quiet)
	if err != nil {
		return nil, err
	}
	return &busProps{m: m, path: path, props: props, emits: emits}, nil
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
	b.props.SetMust(iface, name, v)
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
	b.props.SetMust(iface, name, v)
	b.changed(iface, name)
}

// GetMust is prop.Properties.GetMust.
func (b *busProps) GetMust(iface, name string) any { return b.props.GetMust(iface, name) }

// Get, GetAll and Set are the org.freedesktop.DBus.Properties methods.
func (b *busProps) Get(iface, name string) (dbus.Variant, *dbus.Error) {
	return b.props.Get(iface, name)
}

func (b *busProps) GetAll(iface string) (map[string]dbus.Variant, *dbus.Error) {
	return b.props.GetAll(iface)
}

func (b *busProps) Set(iface, name string, v dbus.Variant) *dbus.Error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.props.Set(iface, name, v); err != nil {
		return err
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
