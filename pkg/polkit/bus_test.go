package polkit

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/sunlightlinux/slinit/internal/dbustest"
)

// fakeBus answers the bus daemon's GetConnectionUnixUser.
type fakeBus struct{ uids map[string]uint32 }

func (b *fakeBus) GetConnectionUnixUser(name string) (uint32, *dbus.Error) {
	uid, ok := b.uids[name]
	if !ok {
		return 0, dbus.NewError("org.freedesktop.DBus.Error.NameHasNoOwner", []any{name})
	}
	return uid, nil
}

type pkSubject struct {
	Kind    string
	Details map[string]dbus.Variant
}

type pkResult struct {
	Authorized bool
	Challenge  bool
	Details    map[string]string
}

// fakePolkit is polkitd's Authority: it records each CheckAuthorization
// and answers from a table keyed by action.
type fakePolkit struct {
	mu      sync.Mutex
	calls   []pkCall
	answers map[string]pkResult
}

type pkCall struct {
	subject pkSubject
	action  string
	details map[string]string
	flags   uint32
	cancel  string
}

func (p *fakePolkit) CheckAuthorization(subject pkSubject, action string, details map[string]string,
	flags uint32, cancel string) (pkResult, *dbus.Error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, pkCall{subject, action, details, flags, cancel})
	r := p.answers[action]
	if r.Details == nil {
		r.Details = map[string]string{}
	}
	return r, nil
}

// recorded returns a copy of the calls so far. The fake runs on the bus
// connection's goroutine, and the race detector cannot see the ordering
// the socket gives, so the test reads under the lock.
func (p *fakePolkit) recorded() []pkCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]pkCall(nil), p.calls...)
}

// New's own bus calls, over a stand-in bus: the uid comes from the bus
// daemon, and polkitd gets the caller as a system-bus-name subject, the
// details, and the interaction flag only when the caller allowed it.
// Until now only Authorize's decision table was tested, with both calls
// replaced.
func TestNewAsksTheBusAndPolkitd(t *testing.T) {
	server, client := dbustest.Pair(t)
	bus := &fakeBus{uids: map[string]uint32{":1.10": 1000, ":1.0": 0}}
	pk := &fakePolkit{answers: map[string]pkResult{
		"org.test.allowed":   {Authorized: true},
		"org.test.challenge": {Challenge: true},
		"org.test.refused":   {},
	}}
	if err := server.Export(bus, "/org/freedesktop/DBus", "org.freedesktop.DBus"); err != nil {
		t.Fatal(err)
	}
	if err := server.Export(pk, authorityPath, authorityName+".Authority"); err != nil {
		t.Fatal(err)
	}
	c := New(client)

	if err := c.Authorize(":1.10", "org.test.allowed", map[string]string{"zone": "Europe/Paris"}, true); err != nil {
		t.Fatalf("authorized action refused: %v", err)
	}
	if len(pk.recorded()) != 1 {
		t.Fatalf("polkitd asked %d times, want 1", len(pk.recorded()))
	}
	got := pk.recorded()[0]
	if got.subject.Kind != "system-bus-name" {
		t.Errorf("subject kind %q", got.subject.Kind)
	}
	if name, _ := got.subject.Details["name"].Value().(string); name != ":1.10" {
		t.Errorf("subject name %v, want the caller :1.10", got.subject.Details["name"])
	}
	if got.action != "org.test.allowed" || got.details["zone"] != "Europe/Paris" {
		t.Errorf("action %q details %v", got.action, got.details)
	}
	if got.flags != 0 || got.cancel != "" {
		t.Errorf("an action that takes no password: flags %d, cancellation id %q; want no prompt", got.flags, got.cancel)
	}

	err := c.Authorize(":1.10", "org.test.challenge", nil, false)
	if err == nil || err.Name != "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired" {
		t.Errorf("challenge without interaction: %v", err)
	}
	calls := pk.recorded()
	if last := calls[len(calls)-1]; last.flags != 0 || last.details == nil {
		t.Errorf("non-interactive call: flags %d details %v (nil details must go as an empty map)",
			last.flags, last.details)
	}
	// Still a challenge with interaction: polkitd had no agent to ask.
	if err := c.Authorize(":1.10", "org.test.challenge", nil, true); err == nil ||
		err.Name != "org.freedesktop.DBus.Error.InteractiveAuthorizationRequired" {
		t.Errorf("challenge with interaction, no agent: %v", err)
	}
	calls = pk.recorded()
	if last := calls[len(calls)-1]; last.flags != allowUserInter || last.cancel == "" || last.subject.Details["name"].Value() != ":1.10" {
		t.Errorf("the prompt was asked for with %+v", last)
	}
	if err := c.Authorize(":1.10", "org.test.refused", nil, true); err == nil ||
		err.Name != "org.freedesktop.DBus.Error.AccessDenied" {
		t.Errorf("refused action: %v", err)
	}
	// A plain no is the answer: no prompt is asked for after it.
	calls, before := pk.recorded(), len(calls)
	if last := calls[len(calls)-1]; len(calls) != before+1 || last.flags != 0 {
		t.Errorf("refused action: asked %d times, last with flags %d; want once, with no prompt", len(calls)-before, last.flags)
	}

	// Root never reaches polkitd.
	n := len(pk.recorded())
	if err := c.Authorize(":1.0", "org.test.refused", nil, false); err != nil {
		t.Errorf("root refused: %v", err)
	}
	if len(pk.recorded()) != n {
		t.Errorf("polkitd was asked about root")
	}

	// A name the bus does not know is refused, not treated as root.
	if err := c.Authorize(":1.99", "org.test.allowed", nil, false); err == nil ||
		err.Name != "org.freedesktop.DBus.Error.AccessDenied" {
		t.Errorf("unknown sender: %v", err)
	}
}

// Without polkitd on the bus a non-root caller is refused: the daemons
// using this act on the whole machine, so they fail closed.
func TestNoPolkitdFailsClosed(t *testing.T) {
	server, client := dbustest.Pair(t)
	bus := &fakeBus{uids: map[string]uint32{":1.10": 1000, ":1.0": 0}}
	if err := server.Export(bus, "/org/freedesktop/DBus", "org.freedesktop.DBus"); err != nil {
		t.Fatal(err)
	}
	c := New(client)
	if err := c.Authorize(":1.10", "org.test.allowed", nil, true); err == nil ||
		err.Name != "org.freedesktop.DBus.Error.AccessDenied" {
		t.Errorf("no polkitd, non-root: %v", err)
	}
	if err := c.Authorize(":1.0", "org.test.allowed", nil, true); err != nil {
		t.Errorf("no polkitd, root: %v", err)
	}

	empty := &Checker{}
	empty.UID, empty.Check = empty.busUID, empty.polkitCheck
	if err := empty.Authorize(":1.0", "org.test.allowed", nil, false); err == nil {
		t.Errorf("no bus connection at all was allowed")
	}
}

// stuckPolkit is a polkitd that never answers until released.
type stuckPolkit struct{ release chan struct{} }

func (p *stuckPolkit) CheckAuthorization(subject pkSubject, action string, details map[string]string,
	flags uint32, cancel string) (pkResult, *dbus.Error) {
	<-p.release
	return pkResult{Authorized: true, Details: map[string]string{}}, nil
}

// A polkitd that does not answer is given up on after Timeout, as
// sd-bus gives up on any call after its default 25 s: the question was
// asked on the caller's behalf, which waited without bound - a screen
// locker taking its delay lock at login, say.
func TestCheckIsBounded(t *testing.T) {
	server, client := dbustest.Pair(t)
	pk := &stuckPolkit{release: make(chan struct{})}
	t.Cleanup(func() { close(pk.release) })
	if err := server.Export(pk, authorityPath, authorityName+".Authority"); err != nil {
		t.Fatal(err)
	}
	c := New(client)
	if c.Timeout != DefaultTimeout || DefaultTimeout != 25*time.Second {
		t.Errorf("Timeout %v, DefaultTimeout %v, want sd-bus's 25s", c.Timeout, DefaultTimeout)
	}
	c.Timeout = 50 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		_, _, err := c.Check(":1.10", "org.test.allowed", nil, false)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("a polkitd that never answered allowed the call")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Check still waiting on polkitd after 10 s")
	}
}

// stuckBus is a bus daemon that never says who a caller is.
type stuckBus struct{ release chan struct{} }

func (b *stuckBus) GetConnectionUnixUser(string) (uint32, *dbus.Error) {
	<-b.release
	return 0, nil
}

// The question about the caller's uid comes first, for every method that
// asks polkitd, and is given up on as well: the caller is then refused,
// not taken for root.
func TestCallerUIDIsBounded(t *testing.T) {
	server, client := dbustest.Pair(t)
	bus := &stuckBus{release: make(chan struct{})}
	t.Cleanup(func() { close(bus.release) })
	if err := server.Export(bus, "/org/freedesktop/DBus", "org.freedesktop.DBus"); err != nil {
		t.Fatal(err)
	}
	c := New(client)
	c.Timeout = 50 * time.Millisecond
	done := make(chan *dbus.Error, 1)
	go func() { done <- c.Authorize(":1.10", "org.test.allowed", nil, false) }()
	select {
	case err := <-done:
		if err == nil || err.Name != "org.freedesktop.DBus.Error.AccessDenied" {
			t.Errorf("a caller nobody identified: %v, want AccessDenied", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Authorize still waiting on the bus daemon after 10 s")
	}
}

// Absent is systemd's bus_error_is_unknown_service, and no bus at all:
// only these let a caller's built-in rule decide.
func TestAbsent(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"}, true},
		{&dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"}, true},
		{dbus.Error{Name: "org.freedesktop.systemd1.NoSuchUnit"}, true},
		{fmt.Errorf("wrapped: %w", dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"}), true},
		{ErrNoBus, true},
		{dbus.Error{Name: "org.freedesktop.DBus.Error.NoReply"}, false},
		{dbus.Error{Name: "org.freedesktop.DBus.Error.TimedOut"}, false},
		{dbus.Error{Name: "org.freedesktop.PolicyKit1.Error.Failed"}, false},
		{context.DeadlineExceeded, false},
		{errors.New("org.freedesktop.DBus.Error.ServiceUnknown"), false},
		{nil, false},
	} {
		if got := Absent(c.err); got != c.want {
			t.Errorf("Absent(%v) = %v, want %v", c.err, got, c.want)
		}
	}
	if _, _, err := (&Checker{}).polkitCheck(":1.x", "a", nil, false); !Absent(err) {
		t.Errorf("no connection: %v, want absent", err)
	}
}
