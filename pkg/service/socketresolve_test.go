package service

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// deadDNS has every look-up that asks a DNS server wait for an answer that
// does not come, until its context ends. asked tells of each query.
func deadDNS(t *testing.T) (asked chan struct{}) {
	t.Helper()
	asked = make(chan struct{}, 100)
	swapVar(t, &net.DefaultResolver, &net.Resolver{PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			select {
			case asked <- struct{}{}:
			default:
			}
			<-ctx.Done()
			return nil, errors.New("no answer")
		}})
	return asked
}

// A host name in socket-listen is looked up without the lock: with a DNS
// server that does not answer, other services start and stop, and a stop of
// this one ends the look-up.
func TestListenNameIsLookedUpOffTheLock(t *testing.T) {
	for name, set1 := range map[string]func(*ProcessService){
		"tcp": func(s *ProcessService) { s.Record().SetSocketPaths([]string{"tcp:slinit-test.invalid.:0"}) },
		"udp, +=": func(s *ProcessService) {
			s.Record().SetSocketPaths([]string{"tcp:127.0.0.1:0", "udp4:slinit-test.invalid.:0"})
		},
		"multicast group": func(s *ProcessService) {
			s.Record().SetSocketPaths([]string{"udp4:127.0.0.1:0"})
			s.Record().SetSocketMulticastGroup("slinit-test.invalid.")
		},
	} {
		t.Run(name, func(t *testing.T) {
			asked := deadDNS(t)
			set, _ := newTestSet()
			s := newOnDemand(t, set, "named", "tcp:127.0.0.1:0", []string{"/bin/sleep", "60"})
			set1(s)
			other := NewInternalService(set, "other")
			set.AddService(other)
			defer stopAndWait(t, set, s)

			go set.StartService(s)
			select {
			case <-asked:
			case <-time.After(20 * time.Second):
				t.Fatal("no look-up")
			}
			free := make(chan struct{})
			go func() { set.StartService(other); close(free) }()
			select {
			case <-free:
			case <-time.After(5 * time.Second):
				// The look-up ends by itself before the test does.
				t.Fatal("nothing else starts while the name is looked up")
			}
			if st := s.State(); st != StateStarting {
				t.Errorf("%v during the look-up, want STARTING", st)
			}
			set.StopService(s)
			if st := waitState(t, s, StateStopped, 10*time.Second); st != StateStopped {
				t.Errorf("%v: the stop waits for the look-up", st)
			}
		})
	}
}

// A name is opened at its address, and a listener shut down is opened again
// there without another look-up.
func TestListenNameOpensAtItsAddress(t *testing.T) {
	set, log := newTestSet()
	s := newOnDemand(t, set, "named", "tcp4:localhost:0", []string{"/bin/sleep", "60"})
	s.SetSocketOnDemand(false)
	s.SetSmoothRecovery(true)
	s.SetRestartDelay(0)
	defer stopAndWait(t, set, s)
	if _, err := resolveListen(context.Background(), "tcp4:localhost:0"); err != nil {
		t.Skipf("no localhost here: %v", err)
	}
	set.StartService(s)
	if st := waitState(t, s, StateStarted, 10*time.Second); st != StateStarted {
		t.Fatalf("%v: %v", st, log.errors)
	}
	set.WithGraphLock(func() {
		if got := s.socketOpened[0]; got != "tcp4:127.0.0.1:0" {
			t.Errorf("opened at %s", got)
		}
	})
	asked := deadDNS(t)
	set.WithGraphLock(func() { s.socketPaths = []string{"tcp4:slinit-test.invalid.:0"} })
	pid := lockedPID(set, s)
	shutDownFirst(t, set, s, unix.SHUT_RDWR)
	unix.Kill(pid, unix.SIGKILL)
	if p := waitForNewPID(set, s, pid, 10*time.Second); p == 0 {
		t.Fatal("not recovered")
	}
	if len(asked) != 0 {
		t.Error("looked up again")
	}
}

// A name that cannot be looked up fails the start, with the reason.
func TestListenNameUnknownFailsTheStart(t *testing.T) {
	swapVar(t, &net.DefaultResolver, &net.Resolver{PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no network") }})
	log := &fmtLogger{}
	set := NewServiceSet(log)
	s := newOnDemand(t, set, "named", "tcp:slinit-test.invalid.:0", []string{"/bin/sleep", "60"})
	set.StartService(s)
	waitUntil(t, "the failure", func() bool {
		failed := false
		set.WithGraphLock(func() { failed = s.startFailed && s.State() == StateStopped })
		return failed
	})
	errs, _ := log.logged()
	if !strings.Contains(errs, `socket-listen[0] "tcp:slinit-test.invalid.:0": tcp listen: lookup slinit-test.invalid.`) {
		t.Errorf("errors %q", errs)
	}
}

func TestListenHasNames(t *testing.T) {
	for v, want := range map[string]bool{
		"/run/a:b": false, "unix:@a": false, "fifo:/a": false, "netlink:route 1": false,
		"tcp:0.0.0.0:80": false, "tcp::80": false, "udp6:[::1]:9000": false, "udp6:[fe80::1%eth0]:9000": false, "tcp:[::]:": false,
		"tcp:80":           false, // refused by net.Listen, with no look-up
		"tcp:localhost:80": true, "udp4:host:1": true, "tcp:127.0.0.1:http": true, "tcp::http": true,
	} {
		if got := listenHasNames(v); got != want {
			t.Errorf("%s: %v", v, got)
		}
	}
}

func TestResolveListenPort(t *testing.T) {
	got, err := resolveListen(context.Background(), "tcp6:[::1]:http")
	if err != nil || got != "tcp6:[::1]:80" {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := resolveListen(context.Background(), "udp:127.0.0.1:no-such-port"); err == nil || !strings.Contains(err.Error(), "udp listen") {
		t.Errorf("%v", err)
	}
}
