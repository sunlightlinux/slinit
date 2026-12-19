package service

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// shutDownFirst shuts the first listener of svc down, as its process
// would on its own copy of the descriptor.
func shutDownFirst(t *testing.T, set *ServiceSet, svc *ProcessService, how int) {
	t.Helper()
	set.WithGraphLock(func() {
		// ENOTCONN is a datagram socket's answer, and it is shut down.
		if err := unix.Shutdown(int(svc.socketFD.Fd()), how); err != nil && err != unix.ENOTCONN {
			t.Error(err)
		}
	})
}

// A process that shuts the listening socket down ends it for every later
// process: the service fails, and opens a new socket when started again,
// instead of launching a process on the dead one for ever. For reading
// alone is enough on a Unix socket.
func TestOnDemandListenerShutDownFailsTheService(t *testing.T) {
	for name, how := range map[string]int{"both ways": unix.SHUT_RDWR, "for reading": unix.SHUT_RD} {
		t.Run(name, func(t *testing.T) {
			sock := filepath.Join(t.TempDir(), "od.sock")
			set, _ := newTestSet()
			svc := newOnDemand(t, set, "od-hup", sock, []string{"/bin/sleep", "60"})
			defer stopAndWait(t, set, svc)
			pid := launchOnDemandFor(t, set, svc, sock)
			shutDownFirst(t, set, svc, how)
			unix.Kill(pid, unix.SIGKILL)

			if got := waitState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
				t.Fatalf("%v with its listener shut down, want STOPPED", got)
			}
			set.WithGraphLock(func() {
				if n := len(svc.demandTriggers); n != 1 {
					t.Errorf("%d processes launched, want the one for the client", n)
				}
				if svc.socketFD != nil {
					t.Error("the dead socket is kept open")
				}
				if svc.stopReason != ReasonFailed {
					t.Errorf("stop reason %v, want a failure", svc.stopReason)
				}
			})

			// A new start has a socket that takes clients again.
			launchOnDemandFor(t, set, svc, sock)
		})
	}
}

// An automatic restart keeps the sockets, and opens the dead one again in
// its place: the client waiting on the other is served, and so is the next
// one on the first.
func TestOnDemandRestartReopensTheDeadListener(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	set, _ := newTestSet()
	svc := newOnDemand(t, set, "od-hup", a, []string{"/bin/sleep", "60"})
	svc.Record().SetSocketPaths([]string{a, b})
	svc.Record().SetAutoRestart(RestartAlways)
	svc.SetRestartDelay(time.Millisecond)
	defer stopAndWait(t, set, svc)
	pid := launchOnDemandFor(t, set, svc, a)
	shutDownFirst(t, set, svc, unix.SHUT_RDWR)
	waiting, err := net.Dial("unix", b)
	if err != nil {
		t.Fatal(err)
	}
	defer waiting.Close()
	unix.Kill(pid, unix.SIGKILL)

	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if p := svc.PID(); p > 0 && p != pid {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%v, no process for the client waiting on the other socket", svc.State())
		}
	}
	if n := svc.Record().RestartCount(); n != 1 {
		t.Errorf("%d restarts, want one", n)
	}
	waiting.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
	if _, err := waiting.Read(make([]byte, 1)); err == nil || !err.(net.Error).Timeout() {
		t.Errorf("the client waiting on the other socket was dropped: %v", err)
	}
	c, err := net.Dial("unix", a)
	if err != nil {
		t.Fatalf("the socket shut down is not open again: %v", err)
	}
	c.Close()
	set.WithGraphLock(func() {
		if sa, err := unix.Getsockname(int(svc.socketFD.Fd())); err != nil || sa.(*unix.SockaddrUnix).Name != a {
			t.Errorf("first descriptor is %v (%v), want %s", sa, err, a)
		}
		if n := len(svc.socketFiles); n != 2 {
			t.Errorf("%d socket files noted, want 2", n)
		}
	})
}

// Every kind of socket that can be shut down is opened again, one with a
// port while a copy of the dead one is still about (the fd store).
func TestReopenDeadSockets(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		listen string
		copied bool
	}{
		{filepath.Join(dir, "s"), true}, {"unixpacket:" + filepath.Join(dir, "p"), true},
		{"unixgram:" + filepath.Join(dir, "g"), true},
		{"tcp4:127.0.0.1:0", true}, {"udp4:127.0.0.1:0", false},
	} {
		for _, how := range []int{unix.SHUT_RD, unix.SHUT_RDWR} {
			set, _ := newTestSet()
			svc := newOnDemand(t, set, "s", tc.listen, nil)
			if err := svc.openSocket(); err != nil {
				t.Fatal(err)
			}
			if strings.HasSuffix(tc.listen, ":0") {
				// The port it got, as one in a description.
				sa, err := unix.Getsockname(int(svc.socketFD.Fd()))
				if err != nil {
					t.Fatal(err)
				}
				addr := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: sa.(*unix.SockaddrInet4).Port}
				svc.socketOpened[0] = tc.listen[:5] + addr.String()
			}
			before := svc.socketFD
			if err := svc.openSocket(); err != nil || svc.socketFD != before {
				t.Errorf("%s: a live socket was opened again (%v)", tc.listen, err)
			}
			if tc.copied {
				fd, err := unix.Dup(int(svc.socketFD.Fd()))
				if err != nil {
					t.Fatal(err)
				}
				defer unix.Close(fd)
			}
			shutDownFirst(t, set, svc, how)
			if err := svc.openSocket(); err != nil {
				t.Errorf("%s shut down (%d): %v", tc.listen, how, err)
			} else if svc.socketFD == before {
				t.Errorf("%s shut down (%d): kept", tc.listen, how)
			}
			svc.closeSocket()
		}
	}
}

// A special file that hangs up is not a socket that was shut down.
func TestSocketShutDownIsForSockets(t *testing.T) {
	var p [2]int
	if err := unix.Pipe2(p[:], unix.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer unix.Close(p[0])
	unix.Close(p[1])
	pfd := []unix.PollFd{{Fd: int32(p[0]), Events: unix.POLLIN | unix.POLLRDHUP}}
	if _, err := unix.Poll(pfd, 0); err != nil || pfd[0].Revents&unix.POLLHUP == 0 {
		t.Fatalf("revents %#x, %v: no hangup to judge", pfd[0].Revents, err)
	}
	if socketShutDown(pfd[0]) {
		t.Error("a pipe without a writer taken for a socket that was shut down")
	}
}

// A restart at once opens the port again: the watcher's own copy of the
// dead socket does not stand in the way.
func TestOnDemandRestartReopensAPort(t *testing.T) {
	set, _ := newTestSet()
	svc := newOnDemand(t, set, "od-udp", "udp4:127.0.0.1:0", []string{"/bin/sleep", "60"})
	svc.Record().SetAutoRestart(RestartAlways)
	svc.SetRestartDelay(0)
	defer stopAndWait(t, set, svc)
	set.StartService(svc)
	if got := waitState(t, svc, StateStarted, 10*time.Second); got != StateStarted {
		t.Fatal(got)
	}
	set.WithGraphLock(func() {
		sa, err := unix.Getsockname(int(svc.socketFD.Fd()))
		if err != nil {
			t.Fatal(err)
		}
		svc.socketOpened[0] = fmt.Sprintf("udp4:127.0.0.1:%d", sa.(*unix.SockaddrInet4).Port)
	})
	shutDownFirst(t, set, svc, unix.SHUT_RDWR)
	for end := time.Now().Add(10 * time.Second); svc.Record().RestartCount() == 0 || svc.State() != StateStarted; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%v after %d restarts", svc.State(), svc.Record().RestartCount())
		}
	}
	set.WithGraphLock(func() {
		p := []unix.PollFd{{Fd: int32(svc.socketFD.Fd()), Events: unix.POLLRDHUP}}
		if _, err := unix.Poll(p, 0); err != nil || socketShutDown(p[0]) {
			t.Errorf("the dead socket is still the service's (%v)", err)
		}
	})
}

// A smooth recovery hands the new process a live socket too; one that
// cannot be opened again fails the recovery, as a failed launch does.
func TestSmoothRecoveryReopensTheDeadListener(t *testing.T) {
	for _, taken := range []bool{false, true} {
		dir := t.TempDir()
		set, _ := newTestSet()
		svc := newOnDemand(t, set, "smooth", filepath.Join(dir, "s"), []string{"/bin/sleep", "60"})
		svc.SetSocketOnDemand(false)
		svc.SetSmoothRecovery(true)
		svc.SetRestartDelay(0)
		set.StartService(svc)
		if got := waitState(t, svc, StateStarted, 10*time.Second); got != StateStarted {
			t.Fatal(got)
		}
		pid := svc.PID()
		shutDownFirst(t, set, svc, unix.SHUT_RDWR)
		if taken {
			file := filepath.Join(dir, "file")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			set.WithGraphLock(func() { svc.socketOpened[0] = file })
		}
		unix.Kill(pid, unix.SIGKILL)
		if taken {
			if got := waitState(t, svc, StateStopped, 10*time.Second); got != StateStopped {
				t.Errorf("%v though its socket could not be opened again", got)
			}
			continue
		}
		for end := time.Now().Add(10 * time.Second); svc.PID() == pid || svc.PID() == 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%v, not recovered", svc.State())
			}
		}
		c, err := net.Dial("unix", filepath.Join(dir, "s"))
		if err != nil {
			t.Errorf("the recovered process was handed the dead socket: %v", err)
		} else {
			c.Close()
		}
		stopAndWait(t, set, svc)
	}
}

// A recovery that fails because a socket cannot be opened again drops the
// environment its env-generator made, which the next start would have used,
// and every socket; the next start opens them all.
func TestSmoothRecoveryFailedReopenLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	ps := []string{filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c")}
	set, _ := newTestSet()
	s := newOnDemand(t, set, "smooth", ps[0], []string{"/bin/sleep", "60"})
	s.Record().SetSocketPaths(ps)
	s.SetSocketOnDemand(false)
	s.SetSmoothRecovery(true)
	s.SetRestartDelay(0)
	s.envGenerator = "/bin/echo A=1"
	defer stopAndWait(t, set, s)
	set.StartService(s)
	if got := waitState(t, s, StateStarted, 10*time.Second); got != StateStarted {
		t.Fatal(got)
	}
	pid := lockedPID(set, s)
	set.WithGraphLock(func() {
		unix.Shutdown(int(s.socketFDs[0].Fd()), unix.SHUT_RDWR)
		os.Remove(ps[1])
		if err := os.WriteFile(ps[1], nil, 0o600); err != nil {
			t.Error(err)
		}
	})
	unix.Kill(pid, unix.SIGKILL)
	if got := waitState(t, s, StateStopped, 10*time.Second); got != StateStopped {
		t.Fatalf("%v though a socket could not be opened again", got)
	}
	set.WithGraphLock(func() {
		s.envMu.Lock()
		fresh := s.startEnvFresh
		s.envMu.Unlock()
		if fresh {
			t.Error("the environment of the failed recovery is kept for the next start")
		}
		if s.pid > 0 || s.doingSmoothRecov || s.socketFD != nil || s.socketFDs != nil || len(s.socketFiles) != 0 {
			t.Errorf("left: pid %d, recovering %v, sockets %v %v, files %v", s.pid, s.doingSmoothRecov, s.socketFD, s.socketFDs, s.socketFiles)
		}
	})
	os.Remove(ps[1])
	set.StartService(s)
	if got := waitState(t, s, StateStarted, 10*time.Second); got != StateStarted {
		t.Fatalf("start after it: %v", got)
	}
	for _, p := range ps {
		if c, err := net.Dial("unix", p); err != nil {
			t.Error(err)
		} else {
			c.Close()
		}
	}
}

// A listener shut down between the trigger and the launch, by a process an
// earlier run left: the one process due is launched, as in systemd, which
// does not look at the socket either, and then the service fails.
func TestOnDemandListenerShutDownBeforeTheLaunch(t *testing.T) {
	for name, hold := range map[string]func(svc *ProcessService, gate string){
		"pre-start-command": func(svc *ProcessService, gate string) {
			svc.SetPreStartCommand([]string{"/bin/sh", "-c", "touch " + gate + ".in; until [ -e " + gate + " ]; do sleep 0.01; done"})
		},
		"start-delay": func(svc *ProcessService, _ string) { svc.SetStartDelay(time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			sock, gate := filepath.Join(dir, "s"), filepath.Join(dir, "go")
			set, _ := newTestSet()
			svc := newOnDemand(t, set, "od-hup", sock, []string{"/bin/true"})
			hold(svc, gate)
			defer stopAndWait(t, set, svc)
			set.StartService(svc)
			waitState(t, svc, StateStarted, 10*time.Second)
			c, err := net.Dial("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			for end := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
				triggered := false
				set.WithGraphLock(func() {
					if triggered = len(svc.demandTriggers) == 1; triggered {
						if svc.PID() > 0 {
							t.Error("launched already")
						}
						unix.Shutdown(int(svc.socketFD.Fd()), unix.SHUT_RDWR)
					}
				})
				if triggered {
					break
				}
				if time.Now().After(end) {
					t.Fatal("the client triggered nothing")
				}
			}
			if err := os.WriteFile(gate, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			if st := waitState(t, svc, StateStopped, 10*time.Second); st != StateStopped {
				t.Fatalf("%v, want STOPPED", st)
			}
			set.WithGraphLock(func() {
				if n := len(svc.demandTriggers); n != 1 || svc.stopReason != ReasonFailed {
					t.Errorf("%d launches, stopped for %v; want one, and a failure", n, svc.stopReason)
				}
			})
		})
	}
}
