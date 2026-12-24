package main

import (
	"fmt"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/godbus/dbus/v5/prop"
)

// sink records what a busEmitter sends; while gate is held it blocks
// as a write to a bus that is not reading does.
type sink struct {
	mu   sync.Mutex
	got  []string
	gate sync.Mutex
}

func (s *sink) send(path dbus.ObjectPath, name string, values ...any) error {
	s.gate.Lock()
	defer s.gate.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, fmt.Sprintf("%s %s %v", path, name, values))
	return nil
}

func (s *sink) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.got...)
}

func quietEmitter(t *testing.T, send func(dbus.ObjectPath, string, ...any) error, size int) (*busEmitter, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var logs []string
	e := newBusEmitter(send, size, func(format string, args ...any) {
		mu.Lock()
		logs = append(logs, fmt.Sprintf(format, args...))
		mu.Unlock()
	})
	return e, &logs
}

// The signals go out in the order they were queued.
func TestBusEmitterOrder(t *testing.T) {
	s := &sink{}
	e, _ := quietEmitter(t, s.send, 4)
	for i := 0; i < 200; i++ {
		for !e.emit("/p", "a.b.S", i) {
			time.Sleep(time.Millisecond)
		}
	}
	e.close()
	got := s.sent()
	if len(got) != 200 {
		t.Fatalf("sent %d, want 200", len(got))
	}
	for i, g := range got {
		if want := fmt.Sprintf("/p a.b.S [%d]", i); g != want {
			t.Fatalf("signal %d is %q, want %q", i, g, want)
		}
	}
}

// With the bus not reading, emit neither blocks nor queues past the
// bound: the rest is dropped, counted, and logged once at the start of
// the burst and once with the count when the bus reads again.
func TestBusEmitterDropsWhenFull(t *testing.T) {
	s := &sink{}
	s.gate.Lock()
	e, logs := quietEmitter(t, s.send, 8)
	// The first is taken by the sender, which is then stuck writing it.
	e.emit("/p", "a.b.S", "stuck")
	for len(e.q) > 0 {
		time.Sleep(time.Millisecond)
	}

	done := make(chan int)
	go func() {
		queued := 0
		for i := 0; i < 100; i++ {
			if e.emit("/p", "a.b.S", i) {
				queued++
			}
		}
		done <- queued
	}()
	var queued int
	select {
	case queued = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("emit blocked on a bus that is not reading")
	}
	if queued != 8 {
		t.Errorf("%d queued, want the queue's 8", queued)
	}
	if d := e.dropped.Load(); d != 92 {
		t.Errorf("dropped %d, want 92", d)
	}
	s.gate.Unlock()
	// The bus reads again: the queued ones go out, then new ones.
	for len(e.q) > 0 {
		time.Sleep(time.Millisecond)
	}
	if !e.emit("/p", "a.b.S", "after") {
		t.Error("dropped with the queue empty")
	}
	e.close()
	want := []string{"/p a.b.S [stuck]"}
	for i := 0; i < 8; i++ {
		want = append(want, fmt.Sprintf("/p a.b.S [%d]", i))
	}
	want = append(want, "/p a.b.S [after]")
	if got := s.sent(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent %v, want %v", got, want)
	}
	l := strings.Join(*logs, "\n")
	if strings.Count(l, "dropping D-Bus signals") != 1 ||
		!strings.Contains(l, "92 D-Bus signals were dropped") {
		t.Errorf("log:\n%s", l)
	}
}

// emit after close is refused, not a panic on a closed channel.
func TestBusEmitterClosed(t *testing.T) {
	s := &sink{}
	e, _ := quietEmitter(t, s.send, 4)
	e.close()
	if e.emit("/p", "a.b.S") {
		t.Error("emit after close queued")
	}
	e.close()
}

// emitTestManager is a manager on a connection to nowhere, whose
// signals land in s.
func emitTestManager(t *testing.T, s *sink) *manager {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	conn, err := dbus.NewConn(a)
	if err != nil {
		t.Fatal(err)
	}
	m := &manager{conn: conn}
	e, _ := quietEmitter(t, s.send, 64)
	m.emitOnce.Do(func() { m.emitter = e })
	return m
}

// A property write queues its PropertiesChanged with the value written,
// and a write held up by a stalled bus holds up nothing: the table is
// not locked while the signal waits.
func TestBusPropsEmit(t *testing.T) {
	s := &sink{}
	m := emitTestManager(t, s)
	props, err := m.exportProps("/o", prop.Map{"a.b": {
		"Moves": {Value: "one", Emit: prop.EmitTrue, Writable: true},
		"Gone":  {Value: uint32(1), Emit: prop.EmitInvalidates},
		"Fixed": {Value: true, Emit: prop.EmitConst},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.gate.Lock()
	done := make(chan struct{})
	go func() {
		props.SetMust("a.b", "Moves", "two")
		props.setIfChanged("a.b", "Moves", "two") // no change, no signal
		props.SetMust("a.b", "Gone", uint32(2))
		if err := props.Set("a.b", "Moves", dbus.MakeVariant("three")); err != nil {
			t.Error(err)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a property write blocked on a stalled bus")
	}
	if v := props.GetMust("a.b", "Moves"); v != "three" {
		t.Errorf("Moves = %v", v)
	}
	s.gate.Unlock()
	m.emitter.close()
	want := []string{
		`/o org.freedesktop.DBus.Properties.PropertiesChanged [a.b map[Moves:"two"] []]`,
		`/o org.freedesktop.DBus.Properties.PropertiesChanged [a.b map[] [Gone]]`,
		`/o org.freedesktop.DBus.Properties.PropertiesChanged [a.b map[Moves:"three"] []]`,
	}
	if got := s.sent(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("sent\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Introspection still tells clients which properties signal.
	kinds := map[string]string{}
	for _, p := range props.Introspection("a.b") {
		for _, a := range p.Annotations {
			if a.Name == "org.freedesktop.DBus.Property.EmitsChangedSignal" {
				kinds[p.Name] = a.Value
			}
		}
	}
	if kinds["Moves"] != "true" || kinds["Gone"] != "invalidates" || kinds["Fixed"] != "const" {
		t.Errorf("EmitsChangedSignal %v", kinds)
	}
}

// A list handed out before a write, to a client's Get or to a signal
// still in the queue, keeps what it held.
func TestBusPropsListsAreNotOverwritten(t *testing.T) {
	m := emitTestManager(t, &sink{})
	list := func(ids ...string) []SessionRef {
		out := []SessionRef{}
		for _, id := range ids {
			out = append(out, SessionRef{ID: id, Path: sessionPath(id)})
		}
		return out
	}
	props, err := m.exportProps("/o", prop.Map{"a.b": {"Sessions": {Value: list("c1", "c2"), Emit: prop.EmitTrue}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := list("c1", "c2")
	for i, write := range []func(string, string, any){props.SetMust, props.setIfChanged} {
		one, derr := props.Get("a.b", "Sessions")
		if derr != nil {
			t.Fatal(derr)
		}
		all, derr := props.GetAll("a.b")
		if derr != nil {
			t.Fatal(derr)
		}
		next := list(fmt.Sprintf("c%d", 3+i), "c9")
		write("a.b", "Sessions", next)
		for how, v := range map[string]any{"Get": one.Value(), "GetAll": all["Sessions"].Value()} {
			if !reflect.DeepEqual(v, want) {
				t.Errorf("write %d: what %s returned before became %v, want %v", i, how, v, want)
			}
		}
		if got := props.GetMust("a.b", "Sessions"); !reflect.DeepEqual(got, next) {
			t.Errorf("write %d: Sessions = %v, want %v", i, got, next)
		}
		want = next
	}
}
