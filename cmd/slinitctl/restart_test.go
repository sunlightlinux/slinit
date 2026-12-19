package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/config"
	"github.com/sunlightlinux/slinit/pkg/control"
	"github.com/sunlightlinux/slinit/pkg/logging"
	"github.com/sunlightlinux/slinit/pkg/service"
)

// restartRig is a daemon with the given service files (@DIR@ is where they
// are), "a" started, and a client connected to it.
func restartRig(t *testing.T, files map[string]string) (*service.ServiceSet, net.Conn, string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		body = strings.ReplaceAll(body, "@DIR@", dir)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ss := service.NewServiceSet(nullServiceLog{})
	ss.SetLoader(config.NewDirLoader(ss, []string{dir}))
	sock := filepath.Join(t.TempDir(), "s")
	srv := control.NewServer(ss, sock, logging.New(logging.LevelError))
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Stop() })

	oldQuiet, oldVer, oldWait := quiet, peerCPVersion, waitTimeout
	quiet, peerCPVersion, waitTimeout, pendingEvents = true, control.CPVersion, 5*time.Second, nil
	t.Cleanup(func() { quiet, peerCPVersion, waitTimeout, pendingEvents = oldQuiet, oldVer, oldWait, nil })
	conn, err := connectSocket(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	t.Cleanup(func() {
		ss.StopAllServices(service.ShutdownHalt)
		restartUntil(t, "nothing active", func() bool { return ss.CountActiveServices() == 0 })
	})

	for name := range files {
		if _, err := loadServiceHandle(conn, name); err != nil {
			t.Fatal(err)
		}
	}
	if s, ok := ss.FindService("a", false).(*service.TriggeredService); ok {
		ss.WithGraphLock(func() { s.SetTrigger(true) })
	}
	if err := cmdStart(conn, "a", false, false); err != nil {
		t.Fatal(err)
	}
	return ss, conn, dir
}

func restartUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("waited in vain for: %s", what)
			return
		}
	}
}

func restartIs(ss *service.ServiceSet, name string, want service.ServiceState) func() bool {
	return func() bool { return ss.FindService(name, false).State() == want }
}

// restartRequest sends a start or stop with flags and returns the reply.
func restartRequest(t *testing.T, conn net.Conn, cmd uint8, name string, flags uint8) uint8 {
	t.Helper()
	h, err := loadServiceHandle(conn, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := control.WritePacket(conn, cmd, append(control.EncodeHandle(h), flags)); err != nil {
		t.Fatal(err)
	}
	rply, _, err := readReply(conn)
	if err != nil {
		t.Fatal(err)
	}
	return rply
}

// A slinitctl older than 4.22.0 does not expect "already started" as the
// answer to the start half of `restart --pin`.
func TestRestartPinIsAnsweredACK(t *testing.T) {
	ss, conn, _ := restartRig(t, map[string]string{"a": "type = internal\n"})
	if r := restartRequest(t, conn, control.CmdStopService, "a", control.StopFlagRestarting); r != control.RplyACK {
		t.Fatalf("stop: reply %d", r)
	}
	pendingEvents = nil
	if r := restartRequest(t, conn, control.CmdStartService, "a", 0x01); r != control.RplyACK {
		t.Fatalf("start: reply %d, want ACK", r)
	}
	h, _ := loadServiceHandle(conn, "a")
	if err := awaitStartOutcome(conn, h, "a"); err != nil {
		t.Error(err)
	}
	if !ss.FindService("a", false).Record().IsStartPinned() {
		t.Error("not pinned")
	}
}

// The stop half of a restart asked for starts what on-success names.
func TestRestartFiresOnSuccess(t *testing.T) {
	for _, noWait := range []bool{false, true} {
		ss, conn, _ := restartRig(t, map[string]string{
			"a":    restartSleeper + "on-success: next\n",
			"next": "type = internal\n",
		})
		if err := cmdRestart(conn, "a", false, false, false, noWait); err != nil {
			t.Errorf("restart: %v", err)
		}
		restartUntil(t, "next STARTED", restartIs(ss, "next", service.StateStarted))
		restartUntil(t, "a STARTED", restartIs(ss, "a", service.StateStarted))
	}
}

const restartSleeper = "type = process\ncommand = /bin/sh -c \"exec sleep 100\"\n"

// A service that stops one it depends on (propagates-stop-to) comes back
// with it after dinit's restart request, which no start follows.
func TestRestartThatStopsItsDependency(t *testing.T) {
	ss, conn, _ := restartRig(t, map[string]string{
		"a":   restartSleeper + "depends-on: dep\npropagates-stop-to: dep\n",
		"dep": restartSleeper,
	})
	stops := &restartStops{}
	ss.FindService("dep", false).Record().AddListener(stops)
	if r := restartRequest(t, conn, control.CmdStopService, "a", 0x04); r != control.RplyACK {
		t.Fatalf("restart: reply %d", r)
	}
	restartUntil(t, "dep stopped", func() bool { return stops.n.Load() == 1 })
	for _, n := range []string{"dep", "a"} {
		restartUntil(t, n+" STARTED again", restartIs(ss, n, service.StateStarted))
	}
}

type restartStops struct{ n atomic.Int32 }

func (s *restartStops) ServiceEvent(_ service.Service, e service.ServiceEvent) {
	if e == service.EventStopped {
		s.n.Add(1)
	}
}

// A second restart asked for while the first still stops the service joins
// it: the dependents come back all the same.
func TestRestartAskedForTwice(t *testing.T) {
	ss, conn, dir := restartRig(t, map[string]string{
		"a": `type = process
command = /bin/sh -c "trap 'while test ! -e @DIR@/go; do sleep 0.02; done; exit 0' TERM; echo >&3; while :; do sleep 0.02; done"
ready-notification = pipefd:3
stop-timeout = 30
`,
		"dept": restartSleeper + "depends-on: a\n",
	})
	if err := cmdStart(conn, "dept", false, false); err != nil {
		t.Fatal(err)
	}
	if r := restartRequest(t, conn, control.CmdStopService, "a", 0x04); r != control.RplyACK {
		t.Fatalf("restart: reply %d", r)
	}
	// Past its dependent, the service is in its own stop.
	restartUntil(t, "dept STOPPED", func() bool {
		return restartIs(ss, "a", service.StateStopping)() && !restartIs(ss, "dept", service.StateStarted)()
	})
	if r := restartRequest(t, conn, control.CmdStopService, "a", 0x04); r != control.RplyACK {
		t.Fatalf("second restart: reply %d", r)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a", "dept"} {
		restartUntil(t, n+" STARTED again", restartIs(ss, n, service.StateStarted))
	}
}

// A restart of a service that is still starting does not call off the start
// of the dependents that wait for it.
func TestRestartWhileStarting(t *testing.T) {
	const waits = "while test ! -e @DIR@/go; do sleep 0.02; done"
	for name, body := range map[string]string{
		"process": "type = process\ncommand = /bin/sh -c \"echo >> @DIR@/runs; " + waits + "; echo >&3; exec sleep 100\"\n" +
			"ready-notification = pipefd:3\nstart-timeout = 0\n",
		"waiting": restartSleeper + "depends-on: first\n",
		// Its start cannot be interrupted: it is restarted once it is up.
		"scripted": "type = scripted\ncommand = /bin/sh -c \"echo >> @DIR@/runs; " + waits + "\"\nstart-timeout = 0\n",
	} {
		for _, noWait := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/no-wait=%v", name, noWait), func(t *testing.T) {
				ss, conn, dir := restartRig(t, map[string]string{
					"a":     "type = internal\n",
					"s":     body,
					"dept":  restartSleeper + "depends-on: s\n",
					"first": "type = process\ncommand = /bin/sh -c \"" + waits + "; echo >&3; exec sleep 100\"\nready-notification = pipefd:3\nstart-timeout = 0\n",
				})
				runs := func() int {
					b, _ := os.ReadFile(filepath.Join(dir, "runs"))
					return len(b)
				}
				if err := cmdStart(conn, "dept", false, true); err != nil {
					t.Fatal(err)
				}
				restartUntil(t, "s STARTING", func() bool { return restartIs(ss, "s", service.StateStarting)() && (name == "waiting" || runs() == 1) })
				done := make(chan error, 1)
				if noWait {
					done <- cmdRestart(conn, "s", false, false, false, true)
				} else {
					go func() { done <- cmdRestart(conn, "s", false, false, false, false) }()
				}
				if name == "process" {
					restartUntil(t, "a second run", func() bool { return runs() == 2 })
				}
				if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Errorf("restart: %v", err)
				}
				for _, n := range []string{"s", "dept"} {
					restartUntil(t, n+" STARTED", restartIs(ss, n, service.StateStarted))
				}
				if n := runs(); name != "waiting" && n != 2 {
					t.Errorf("%d runs, want 2", n)
				}
			})
		}
	}
}

// A restart of a service that waits out its restart-delay starts it now, and
// keeps the start of the dependents that wait for it.
func TestRestartDuringTheRestartDelay(t *testing.T) {
	for _, noWait := range []bool{false, true} {
		ss, conn, dir := restartRig(t, map[string]string{
			"a":    "type = internal\n",
			"s":    "type = process\ncommand = /bin/sh -c \"test -e @DIR@/go || exit 1; exec sleep 100\"\nrestart = yes\nrestart-delay = 3600\n",
			"dept": restartSleeper + "depends-on: s\nrestart = yes\n",
		})
		if err := cmdStart(conn, "dept", false, true); err != nil {
			t.Fatal(err)
		}
		s := ss.FindService("s", false)
		restartUntil(t, "s waiting out its delay", func() bool { return ss.RestartPending(s) })
		if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := cmdRestart(conn, "s", false, false, false, noWait); err != nil {
			t.Errorf("restart: %v", err)
		}
		for _, n := range []string{"s", "dept"} {
			restartUntil(t, n+" STARTED", restartIs(ss, n, service.StateStarted))
		}
	}
}

// A start pin that comes before the start under way is over keeps the
// service up. The restart that was to follow is off, and its client is told.
func TestRestartCalledOffByAPin(t *testing.T) {
	for _, pinned := range []string{"s", "dept"} {
		t.Run(pinned, func(t *testing.T) {
			ss, conn, dir := restartRig(t, map[string]string{
				"a":    "type = internal\n",
				"s":    "type = scripted\ncommand = /bin/sh -c \"echo >> @DIR@/runs; while test ! -e @DIR@/go; do sleep 0.02; done\"\nstart-timeout = 0\n",
				"dept": restartSleeper + "depends-on: s\n",
			})
			if err := cmdStart(conn, "dept", false, true); err != nil {
				t.Fatal(err)
			}
			runs := func() int { b, _ := os.ReadFile(filepath.Join(dir, "runs")); return len(b) }
			restartUntil(t, "the start of s", func() bool { return runs() == 1 })
			done := make(chan error, 1)
			go func() { done <- cmdRestart(conn, "s", false, false, false, false) }()
			restartUntil(t, "the restart to be noted", ss.ClientRestartPending)
			ss.PinStartService(ss.FindService(pinned, false))
			defer ss.UnpinService(ss.FindService(pinned, false))
			if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil || !strings.Contains(err.Error(), "cancelled") {
				t.Errorf("restart: %v, want it cancelled", err)
			}
			restartUntil(t, "dept STARTED", restartIs(ss, "dept", service.StateStarted))
			if n := runs(); n != 1 {
				t.Errorf("%d runs, want 1", n)
			}
		})
	}
}

// Masked while it is starting, a service is stopped by a restart and its
// start refused, as before a restart was one request there.
func TestRestartOfAMaskedStartingService(t *testing.T) {
	ss, conn, dir := restartRig(t, map[string]string{
		"a": "type = internal\n",
		"s": "type = process\ncommand = /bin/sleep 100\nready-notification = pipefd:3\nstart-timeout = 0\n",
	})
	if err := cmdStart(conn, "s", false, true); err != nil {
		t.Fatal(err)
	}
	restartUntil(t, "s STARTING", restartIs(ss, "s", service.StateStarting))
	s := filepath.Join(dir, "s")
	if err := os.Remove(s); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", s); err != nil {
		t.Fatal(err)
	}
	if err := cmdRestart(conn, "s", false, false, false, false); err == nil {
		t.Error("the restart of a masked service succeeded")
	}
	restartUntil(t, "s STOPPED", restartIs(ss, "s", service.StateStopped))
}
