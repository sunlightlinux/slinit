package service

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
	"time"
)

// openOf counts the descriptors of this process open on path.
func openOf(t *testing.T, path string) (n int) {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range fds {
		if l, err := os.Readlink("/proc/self/fd/" + fd.Name()); err == nil && l == path {
			n++
		}
	}
	return n
}

// A service whose log rotation a reload took away writes its logfile itself:
// slinit keeps no descriptor of it, however often the service starts.
func TestLogfileIsClosedOnceRotationIsDropped(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1)) // a collection closes it too
	set, _ := newTestSet()
	log := filepath.Join(t.TempDir(), "log")
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.SetLogType(LogToFile)
	svc.SetLogFileDetails(log, 0o600, -1, -1)
	svc.SetLogRotation(1<<20, 2, 0)
	set.AddService(svc)
	for i := 0; i < 3; i++ {
		set.StartService(svc)
		mustReachState(t, svc, StateStarted)
		if i > 0 {
			if n := openOf(t, log); n != 0 {
				t.Errorf("start %d without rotation: %d descriptors of the logfile open in slinit", i, n)
			}
		}
		stopWithin(t, set, svc, 10*time.Second)
		svc.SetLogRotation(0, 0, 0)
	}
}

// With log-forward-udp and nothing else each start has a socket of its own.
// A restart, which does not go through the service becoming inactive, closes
// the last one's.
func TestForwardSocketIsClosedAtARestart(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	dst, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.SetLogForward(dst.LocalAddr().String(), "", 1, "p")
	svc.SetRestartDelay(0)
	svc.Record().SetAutoRestart(RestartAlways)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	defer stopWithin(t, set, svc, 10*time.Second)
	var old []*SyslogForwarder
	for i := 0; i < 2; i++ {
		set.queueMu.Lock()
		old = append(old, svc.syslogForwarderOnly)
		pid := svc.pid
		set.queueMu.Unlock()
		killIfAlive(pid)
		waitUntil(t, "the next run", func() bool {
			p := svc.PID()
			return p > 0 && p != pid && svc.State() == StateStarted
		})
	}
	for i, fw := range old {
		waitUntil(t, fmt.Sprintf("the socket of run %d to close", i), func() bool { return fw.conn.Load() == nil })
	}
}

// A restart after a reload that took the output-logger away as well ends the
// logger, and the pipe to it.
func TestOutputLoggerEndsOnceItIsDropped(t *testing.T) {
	set, _ := newTestSet()
	svc := NewProcessService(set, "p")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.SetLogType(LogToFile)
	svc.SetLogFileDetails(filepath.Join(t.TempDir(), "log"), 0o600, -1, -1)
	svc.SetOutputLogger([]string{"/bin/cat"})
	svc.SetRestartDelay(0)
	svc.Record().SetAutoRestart(RestartAlways)
	set.AddService(svc)
	set.StartService(svc)
	mustReachState(t, svc, StateStarted)
	defer stopWithin(t, set, svc, 10*time.Second)
	set.queueMu.Lock()
	sink, pid := svc.logRotator.sink.(*os.File), svc.pid
	svc.SetOutputLogger(nil)
	set.queueMu.Unlock()
	killIfAlive(pid)
	waitUntil(t, "the next run", func() bool {
		p := svc.PID()
		return p > 0 && p != pid && svc.State() == StateStarted
	})
	set.queueMu.Lock()
	defer set.queueMu.Unlock()
	if svc.loggerSup != nil {
		t.Error("the dropped output-logger runs on")
	}
	if _, err := sink.Stat(); err == nil {
		t.Error("the pipe to the dropped output-logger is open")
	}
}
