package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/dbusservice"
	"github.com/sunlightlinux/slinit/pkg/pathwatch"
)

// slinitctl wait-bus-name: exit 0 once a D-Bus name has an owner. It is
// also what slinit runs as the ready check of a service with bus-name, so
// that PID 1 has nothing to do with the bus: one process waits, as the
// service's user, and is killed with the start-timeout.

// busSetupTimeout bounds the part in which the bus owes an answer: the
// handshake, the subscription and the question. A bus that takes the
// connection and says nothing is tried again.
var busSetupTimeout = 30 * time.Second

// How long to wait for the bus before trying it again without a sign that
// its socket changed. The first tries come close together, since a bus
// binds its socket a moment before it listens on it.
const (
	busRetryMin       = 20 * time.Millisecond
	busRetryMax       = time.Second     // nothing tells when the socket changes
	busRetryMaxNotify = 5 * time.Second // inotify does
)

// cmdWaitBusName waits for name on the system bus, or on the user's own.
// timeout 0 is no limit.
func cmdWaitBusName(name string, userBus bool, timeout time.Duration) error {
	if !config.IsValidDBusName(name) {
		return usagef("wait-bus-name: invalid D-Bus name %q (expected e.g. org.example.MyService)", name)
	}
	bus := "system"
	if userBus {
		bus = "session"
	}
	addr := busAddress(userBus, os.Getenv, os.Getuid())
	if err := checkBusAddress(addr); err != nil {
		return fmt.Errorf("wait-bus-name: the %s bus: %w", bus, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(context.Background(), timeout)
	}
	defer cancel()
	if err := waitBusName(ctx, addr, name); err != nil {
		return fmt.Errorf("wait-bus-name: %s has no owner on the %s bus after %v (%w)", name, bus, timeout, err)
	}
	return nil
}

// busAddress is where the bus is. The library's own search is not used: it
// starts a session bus (dbus-launch) where it finds none, and takes a
// socket that is not there yet for no bus at all.
func busAddress(userBus bool, getenv func(string) string, uid int) string {
	if !userBus {
		if a := getenv("DBUS_SYSTEM_BUS_ADDRESS"); a != "" {
			return a
		}
		return "unix:path=/run/dbus/system_bus_socket;unix:path=/var/run/dbus/system_bus_socket"
	}
	if a := getenv("DBUS_SESSION_BUS_ADDRESS"); a != "" && !strings.HasPrefix(a, "autolaunch:") {
		return a
	}
	dir := getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = "/run/user/" + strconv.Itoa(uid)
	}
	return "unix:path=" + dbus.EscapeBusAddressValue(dir+"/bus")
}

// checkBusAddress refuses an address no wait can make usable.
func checkBusAddress(addr string) error {
	for _, a := range strings.Split(addr, ";") {
		switch transport, _, _ := strings.Cut(a, ":"); transport {
		case "unix", "tcp", "nonce-tcp", "unixexec":
			return nil
		}
	}
	return fmt.Errorf("unsupported address %q", addr)
}

// busSocketPaths are the sockets addr names in the file system.
func busSocketPaths(addr string) (paths []string) {
	for _, a := range strings.Split(addr, ";") {
		keys, ok := strings.CutPrefix(a, "unix:")
		if !ok {
			continue
		}
		for _, kv := range strings.Split(keys, ",") {
			if v, ok := strings.CutPrefix(kv, "path="); ok {
				if p, err := dbus.UnescapeBusAddressValue(v); err == nil && strings.HasPrefix(p, "/") {
					paths = append(paths, p)
				}
			}
		}
	}
	return paths
}

// waitBusName returns nil once name has an owner on the bus at addr. A bus
// that is not there yet, or goes away, is waited for. The error is that of
// the end of ctx, with what kept the bus from answering if anything did.
func waitBusName(ctx context.Context, addr, name string) error {
	var (
		changed  <-chan struct{}
		watching bool
		retryMax = busRetryMax
		retry    = busRetryMin
	)
	for {
		err := waitOwner(ctx, addr, name)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			if errors.Is(err, ctx.Err()) {
				return ctx.Err()
			}
			return fmt.Errorf("%w; %v", ctx.Err(), err)
		}
		if !watching {
			watching = true
			if ch, stop := watchBusSocket(busSocketPaths(addr)); ch != nil {
				defer stop()
				changed, retryMax = ch, busRetryMaxNotify
				// It may have come before the watch did.
				continue
			}
		}
		t := time.NewTimer(retry)
		select {
		case <-changed:
			retry = busRetryMin
		case <-t.C:
			retry = min(2*retry, retryMax)
		case <-ctx.Done():
			t.Stop()
			return fmt.Errorf("%w; %v", ctx.Err(), err)
		}
		t.Stop()
	}
}

// watchBusSocket gives a channel that gets a value when one of paths
// appears or is replaced; nil where that cannot be watched.
func watchBusSocket(paths []string) (<-chan struct{}, func()) {
	if len(paths) == 0 {
		return nil, nil
	}
	w, err := pathwatch.New(noLog{})
	if err != nil {
		return nil, nil
	}
	go w.Run()
	var specs []pathwatch.Spec
	for _, p := range paths {
		specs = append(specs, pathwatch.Spec{Path: p, Trigger: pathwatch.TriggerChanged})
	}
	ch := make(chan struct{}, 1)
	if _, err := w.Register("bus", specs, func(pathwatch.Spec) { poke(ch) }); err != nil {
		w.Close()
		return nil, nil
	}
	return ch, w.Close
}

type noLog struct{}

func (noLog) Info(string, ...any)  {}
func (noLog) Warn(string, ...any)  {}
func (noLog) Error(string, ...any) {}

// poke leaves a value in ch unless there is one.
func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

const (
	busDriver     = "org.freedesktop.DBus"
	busDriverPath = dbus.ObjectPath("/org/freedesktop/DBus")
)

// waitOwner waits on one connection. It subscribes first and asks then, so
// that no owner is missed in between, and asks once. GetNameOwner does not
// start an activatable service.
func waitOwner(ctx context.Context, addr, name string) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	setup := time.AfterFunc(busSetupTimeout, func() { cancel(errors.New("the bus does not answer")) })
	defer setup.Stop()

	h := &ownerSignals{name: name, owned: make(chan struct{}, 1)}
	opts := append(dbusservice.CloseReceivedFDs(), dbus.WithContext(ctx), dbus.WithSignalHandler(h))
	conn, err := dbus.Connect(addr, opts...)
	if err != nil {
		return busError(ctx, err)
	}
	defer conn.Close()
	if err := conn.AddMatchSignalContext(ctx,
		dbus.WithMatchSender(busDriver), dbus.WithMatchObjectPath(busDriverPath),
		dbus.WithMatchInterface(busDriver), dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, name)); err != nil {
		return busError(ctx, err)
	}
	var owner string
	err = conn.BusObject().CallWithContext(ctx, busDriver+".GetNameOwner", 0, name).Store(&owner)
	if err == nil {
		return nil
	}
	var de dbus.Error
	if !errors.As(err, &de) || de.Name != "org.freedesktop.DBus.Error.NameHasNoOwner" {
		return busError(ctx, err)
	}
	setup.Stop()

	select {
	case <-h.owned:
		return nil
	case <-conn.Context().Done():
	}
	// The signal may have been the last thing to come.
	select {
	case <-h.owned:
		return nil
	default:
		return busError(ctx, errors.New("lost the connection to the bus"))
	}
}

// busError is err, or why ctx ended if it did.
func busError(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	return err
}

// ownerSignals is the connection's signal handler. Anyone on the bus may
// send this connection a signal, whatever it subscribed to, so only what
// the bus itself says counts, and nothing is queued.
type ownerSignals struct {
	name  string
	owned chan struct{}
}

func (h *ownerSignals) DeliverSignal(_, _ string, s *dbus.Signal) {
	if s.Sender != busDriver || s.Path != busDriverPath || s.Name != busDriver+".NameOwnerChanged" || len(s.Body) != 3 {
		return
	}
	name, _ := s.Body[0].(string)
	owner, _ := s.Body[2].(string)
	if name == h.name && owner != "" {
		poke(h.owned)
	}
}
