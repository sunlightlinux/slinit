package service

import (
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// lateWatcher is a watcher whose timeout ran out long ago, as one finds it
// when slinit itself has not run meanwhile. loop starts it.
func lateWatcher(t *testing.T) (svc *ProcessService, w *os.File, loop func(*process.NotifySocketListener) chan struct{}) {
	t.Helper()
	set, _ := newTestSet()
	svc = NewProcessService(set, "wd-late")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	svc.watchdogKick.Store(monoNow() - int64(2*time.Hour))
	stop, done := make(chan struct{}), make(chan struct{})
	started := false
	loop = func(sock *process.NotifySocketListener) chan struct{} {
		started = true
		go svc.watchdogLoop(r, sock, time.Hour, stop, done)
		return done
	}
	t.Cleanup(func() {
		close(stop)
		w.Close() // wakes a read
		if started {
			<-done
		}
		r.Close()
	})
	return svc, w, loop
}

// keptAlive waits for the watcher to take a keepalive, or to give up.
func keptAlive(t *testing.T, svc *ProcessService, done chan struct{}) bool {
	t.Helper()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return false
		case <-tick.C:
			if monoNow()-svc.watchdogKick.Load() < int64(time.Hour) {
				return true
			}
		}
	}
}

// A keepalive already in the pipe when slinit comes to look at a timeout that
// has run out: the service is alive, slinit was late.
func TestWatchdogKeepaliveReadLate(t *testing.T) {
	svc, w, loop := lateWatcher(t)
	if _, err := w.Write([]byte("p")); err != nil {
		t.Fatal(err)
	}
	if !keptAlive(t, svc, loop(nil)) {
		t.Error("a service whose keepalive was waiting to be read counts as hung")
	}
}

// Without one it is a miss, and the look must not wait for it.
func TestWatchdogLateWithoutKeepalive(t *testing.T) {
	svc, _, loop := lateWatcher(t)
	if keptAlive(t, svc, loop(nil)) {
		t.Error("a service that sent no keepalive does not count as hung")
	}
}

// slowNotify hands WATCHDOG=1 to the service, once release is closed.
type slowNotify struct {
	svc     *ProcessService
	busy    chan struct{}
	release chan struct{}
}

func (h *slowNotify) OnNotify(msg process.NotifyMessage, _ []*os.File) {
	if msg.Watchdog {
		h.svc.sdNotify(false, true)
		return
	}
	close(h.busy)
	<-h.release
}

func sendNotify(t *testing.T, path, msg string) {
	t.Helper()
	c, err := net.Dial("unixgram", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := c.Write([]byte(msg)); err != nil {
		t.Fatal(err)
	}
}

// The same with sd_notify: the keepalive is on the notify socket, behind a
// message slinit has not finished with.
func TestWatchdogKeepaliveOnNotifySocketLate(t *testing.T) {
	old := watchdogSyncWait
	watchdogSyncWait = time.Minute
	t.Cleanup(func() { watchdogSyncWait = old })
	dir, err := os.MkdirTemp("", "wd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		process.SetNotifySocketRoot("/run/slinit/notify")
		os.RemoveAll(dir)
	})
	process.SetNotifySocketRoot(filepath.Join(dir, "n"))

	svc, w, loop := lateWatcher(t)
	svc.sdPipeW, svc.sdReady = w, true
	l, err := process.NewNotifySocketListener("wd-late", uint32(os.Getuid()), uint32(os.Getgid()))
	if err != nil {
		t.Fatal(err)
	}
	h := &slowNotify{svc: svc, busy: make(chan struct{}), release: make(chan struct{})}
	l.Start(h)
	t.Cleanup(l.Stop)
	sendNotify(t, l.Path(), "STATUS=busy")
	sendNotify(t, l.Path(), "WATCHDOG=1")
	<-h.busy

	done := loop(l)
	select {
	case <-done: // a watcher that does not wait for the socket gives up here
	case <-time.After(50 * time.Millisecond):
	}
	close(h.release)
	if !keptAlive(t, svc, done) {
		t.Error("a service whose WATCHDOG=1 was waiting on the notify socket counts as hung")
	}
}
