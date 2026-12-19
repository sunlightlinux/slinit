package service

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

// A start that fails after the output was set up must not keep the pipe.
func TestFailedStartDropsBufferPipe(t *testing.T) {
	set, _ := newTestSet()
	proc := NewProcessService(set, "proc")
	proc.SetLogType(LogToBuffer)
	proc.SetLogBufMax(4096)
	proc.SetCommand([]string{"/nonexistent/command"})
	scripted := NewScriptedService(set, "scripted")
	scripted.SetLogType(LogToBuffer)
	scripted.SetLogBufMax(4096)
	scripted.SetStartCommand([]string{"/nonexistent/command"})
	bg := NewBGProcessService(set, "bg")
	bg.SetLogType(LogToBuffer)
	bg.SetLogBufMax(4096)
	bg.SetCommand([]string{"/nonexistent/command"})
	bg.SetPIDFile(filepath.Join(t.TempDir(), "pid"))

	for _, c := range []struct {
		svc Service
		buf func() *LogBuffer
	}{
		{proc, func() *LogBuffer { return proc.logBuf }},
		{scripted, func() *LogBuffer { return scripted.logBuf }},
		{bg, func() *LogBuffer { return bg.logBuf }},
	} {
		t.Run(c.svc.Name(), func(t *testing.T) {
			set.AddService(c.svc)
			set.StartService(c.svc)
			if got := waitState(t, c.svc, StateStopped, 5*time.Second); got != StateStopped {
				t.Fatalf("state = %v, want STOPPED", got)
			}
			set.queueMu.Lock()
			defer set.queueMu.Unlock()
			buf := c.buf()
			if buf == nil {
				t.Fatal("setup: the start did not get as far as its output")
			}
			if buf.pipeR != nil || buf.pipeW != nil {
				t.Errorf("the failed start kept its pipe: read end %v, write end %v", buf.pipeR, buf.pipeW)
			}
		})
	}
}

// openPipesAndFiles counts this process's pipe ends, and its open files
// below dir.
func openPipesAndFiles(t *testing.T, dir string) map[string]int {
	t.Helper()
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	open := map[string]int{}
	for _, fd := range fds {
		l, err := os.Readlink("/proc/self/fd/" + fd.Name())
		if err == nil && (strings.HasPrefix(l, "pipe:") || strings.HasPrefix(l, dir+"/")) {
			open[l]++
		}
	}
	return open
}

// With no descriptor left for the readiness pipe the start fails, and what
// was opened for its output must be closed then, not when a collection
// comes to it: slinit is short of them.
func TestFailedStartKeepsNoDescriptors(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	for name, output := range map[string]func(*ProcessService, string){
		"loggers": func(s *ProcessService, _ string) {
			s.SetLogType(LogToCommand)
			s.SetOutputLogger([]string{"/bin/cat"})
			s.SetErrorLogger([]string{"/bin/cat"})
		},
		"logfile": func(s *ProcessService, dir string) {
			s.SetLogType(LogToFile)
			s.SetLogFileDetails(filepath.Join(dir, "out"), 0o600, -1, -1)
			s.SetLogRotation(1000, 2, 0)
			s.SetOutputLogger([]string{"/bin/cat"})
			s.SetStderrLogFile(filepath.Join(dir, "err"))
		},
		"buffer": func(s *ProcessService, _ string) {
			s.SetLogType(LogToBuffer)
			s.SetLogBufMax(4096)
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			set, _ := newTestSet()
			svc := NewProcessService(set, "svc")
			svc.SetCommand([]string{"/bin/sleep", "1000"})
			output(svc, dir)
			svc.SetReadyNotification(3, "")
			set.AddService(svc)
			before := openPipesAndFiles(t, dir)
			opened := 0
			swapVar(t, &newPipe, func() (*os.File, *os.File, error) {
				// New ones only: a pipe an earlier test left can be
				// closed meanwhile, and the totals then come out even.
				for l := range openPipesAndFiles(t, dir) {
					if before[l] == 0 {
						opened++
					}
				}
				return noDescriptors()
			})
			set.StartService(svc)
			if st := svc.State(); st != StateStopped {
				t.Fatalf("state = %v, want STOPPED", st)
			}
			if opened <= 0 {
				t.Fatal("setup: nothing was open for the output when the pipe was made")
			}
			waitUntil(t, "the output's descriptors to be closed", func() bool {
				for l, n := range openPipesAndFiles(t, dir) {
					if n > before[l] {
						return false
					}
				}
				return true
			})
		})
	}
}

// A service that stopped must not keep the pipe of its output-logger,
// which is gone, until it is started again.
func TestStoppedServiceKeepsNoLoggerPipe(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	dir := t.TempDir()
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	svc.SetCommand([]string{"/bin/sleep", "1000"})
	svc.SetLogType(LogToFile)
	svc.SetLogFileDetails(filepath.Join(dir, "out"), 0o600, -1, -1)
	svc.SetOutputLogger([]string{"/bin/cat"})
	set.AddService(svc)
	before := openPipesAndFiles(t, dir)
	set.StartService(svc)
	if st := waitState(t, svc, StateStarted, 20*time.Second); st != StateStarted {
		t.Fatalf("state = %v, want STARTED", st)
	}
	set.StopService(svc)
	if st := waitState(t, svc, StateStopped, 20*time.Second); st != StateStopped {
		t.Fatalf("state = %v, want STOPPED", st)
	}
	waitUntil(t, "the output's descriptors to be closed", func() bool {
		for l, n := range openPipesAndFiles(t, dir) {
			if n > before[l] {
				return false
			}
		}
		return true
	})
}

// openOutputs counts this process's pipe ends and UDP sockets.
func openOutputs(t *testing.T) int {
	t.Helper()
	udp := map[string]bool{}
	for _, f := range []string{"/proc/self/net/udp", "/proc/self/net/udp6"} {
		b, _ := os.ReadFile(f)
		for _, l := range strings.Split(string(b), "\n") {
			if c := strings.Fields(l); len(c) > 9 {
				udp["socket:["+c[9]+"]"] = true
			}
		}
	}
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, fd := range fds {
		if l, err := os.Readlink("/proc/self/fd/" + fd.Name()); err == nil && (strings.HasPrefix(l, "pipe:") || udp[l]) {
			n++
		}
	}
	return n
}

// The UDP socket of log-forward-udp and the pipe of the output-logger go
// with a start that fails at its rotator, and with a stop.
func TestLogForwardSocketIsClosed(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	set, _ := newTestSet()
	svc := NewProcessService(set, "svc")
	svc.SetCommand([]string{"/bin/sleep", "1000"})
	svc.SetLogType(LogToFile)
	svc.SetLogFileDetails(filepath.Join(t.TempDir(), "out"), 0o600, -1, -1)
	svc.SetOutputLogger([]string{"/bin/cat"})
	svc.SetLogForward("127.0.0.1:9", "rfc3164", 3, "")
	svc.SetLogFilters([]string{"("}, nil)
	set.AddService(svc)
	before := openOutputs(t)
	closed := func() bool { return openOutputs(t) <= before }

	set.StartService(svc)
	if st := svc.State(); st != StateStopped {
		t.Fatalf("state = %v, want STOPPED", st)
	}
	waitUntil(t, "the failed start's descriptors to be closed", closed)

	svc.SetLogFilters(nil, nil)
	set.StartService(svc)
	if st := waitState(t, svc, StateStarted, 20*time.Second); st != StateStarted {
		t.Fatalf("state = %v, want STARTED", st)
	}
	if closed() {
		t.Fatal("setup: the service has no pipe and no socket")
	}
	set.StopService(svc)
	if st := waitState(t, svc, StateStopped, 20*time.Second); st != StateStopped {
		t.Fatalf("state = %v, want STOPPED", st)
	}
	waitUntil(t, "the stopped service's descriptors to be closed", closed)
}
