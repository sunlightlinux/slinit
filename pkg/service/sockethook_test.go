package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// hookedSocket is a service with a socket whose commands write their name to
// a log, with whether the socket's file is there.
func hookedSocket(t *testing.T, set *ServiceSet, command ...string) (s *ProcessService, sock string, log func() string) {
	t.Helper()
	dir := t.TempDir()
	sock = filepath.Join(dir, "s")
	file := filepath.Join(dir, "log")
	say := func(what string) []string {
		return []string{"/bin/sh", "-c", `test -S "$2" && w=open || w=closed; echo "$1 $w" >> "$3"`, "sh", what, sock, file}
	}
	s = NewProcessService(set, "hooked")
	set.AddService(s)
	s.SetCommand(command)
	s.Record().SetSocketDetails(sock, 0600, -1, -1)
	s.Record().SetSocketPaths([]string{sock})
	s.Record().SetSocketOptions(SocketOptions{PreStart: say("pre"), PostStart: say("post"), PostStop: say("stop")})
	return s, sock, func() string {
		b, _ := os.ReadFile(file)
		return strings.ReplaceAll(strings.TrimSpace(string(b)), "\n", ", ")
	}
}

func waitLog(t *testing.T, log func() string, want string) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); log() != want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the commands ran as %q, want %q", log(), want)
		}
	}
}

// The commands of a socket run once each time it is opened and closed, in
// systemd's order: ExecStartPre= before there is a socket, ExecStartPost=
// when it is there, ExecStopPost= when it is gone.
func TestSocketHooksRunAroundTheSocket(t *testing.T) {
	set, _ := newTestSet()
	s, _, log := hookedSocket(t, set, "/bin/sleep", "60")
	set.StartService(s)
	if st := waitState(t, s, StateStarted, 20*time.Second); st != StateStarted {
		t.Fatalf("%v, want STARTED", st)
	}
	waitLog(t, log, "pre closed, post open")
	set.StopService(s)
	waitState(t, s, StateStopped, 20*time.Second)
	waitLog(t, log, "pre closed, post open, stop closed")
	set.StartService(s)
	waitState(t, s, StateStarted, 20*time.Second)
	waitLog(t, log, "pre closed, post open, stop closed, pre closed, post open")
	stopAndWait(t, set, s)
	waitLog(t, log, "pre closed, post open, stop closed, pre closed, post open, stop closed")
}

// An automatic restart keeps the sockets open, and their commands are not run
// again: in systemd they are of the socket unit, which does not restart.
func TestSocketHooksNotRunByARestart(t *testing.T) {
	set, _ := newTestSet()
	again := filepath.Join(t.TempDir(), "again")
	s, _, log := hookedSocket(t, set, "/bin/sh", "-c", `test -e "$1" && exec sleep 60; : > "$1"; exit 1`, "sh", again)
	s.Record().SetAutoRestart(RestartAlways)
	set.StartService(s)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(again); err == nil && s.State() == StateStarted && s.PID() > 0 {
			if b, _ := os.ReadFile("/proc/" + itoa(uint64(s.PID())) + "/comm"); strings.TrimSpace(string(b)) == "sleep" {
				break
			}
		}
		if time.Now().After(end) {
			t.Fatal("not restarted")
		}
	}
	stopAndWait(t, set, s)
	waitLog(t, log, "pre closed, post open, stop closed")
}

// A socket-pre-start-command that fails fails the start: no socket, no
// process, and nothing to run after the socket, as in systemd.
func TestSocketPreStartFailureFailsTheStart(t *testing.T) {
	set, _ := newTestSet()
	s, sock, log := hookedSocket(t, set, "/bin/sleep", "60")
	o := s.Record().SocketOptions()
	o.PreStart = []string{"/bin/false"}
	s.Record().SetSocketOptions(o)
	set.StartService(s)
	if st := waitState(t, s, StateStopped, 20*time.Second); st != StateStopped {
		t.Fatalf("%v, want STOPPED", st)
	}
	if !s.Record().DidStartFail() {
		t.Error("the start is not reported as failed")
	}
	if _, err := os.Lstat(sock); err == nil || !s.socketHook.Load().ended() || log() != "" {
		t.Errorf("socket %v, commands run %q", err, log())
	}
}

// A stop ends a command that hangs, before and after the socket is opened;
// other services go on meanwhile.
func TestStopEndsASocketHook(t *testing.T) {
	for _, which := range []string{"pre", "post"} {
		t.Run(which, func(t *testing.T) {
			set, _ := newTestSet()
			s, _, log := hookedSocket(t, set, "/bin/sleep", "60")
			o := s.Record().SocketOptions()
			up := filepath.Join(t.TempDir(), "up")
			hang := []string{"/bin/sh", "-c", `: > "$1"; sleep 600`, "sh", up}
			want := "pre closed, stop closed"
			if which == "pre" {
				o.PreStart, want = hang, ""
			} else {
				o.PostStart = hang
			}
			s.Record().SetSocketOptions(o)
			set.StartService(s)
			for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if _, err := os.Stat(up); err == nil {
					break
				}
				if time.Now().After(end) {
					t.Fatal("the command does not run")
				}
			}
			requireQueueMuFree(t, set, "socket command")
			set.StopService(s)
			if st := waitState(t, s, StateStopped, 20*time.Second); st != StateStopped {
				t.Fatalf("%v: the stop waits for the command", st)
			}
			waitLog(t, log, want)
		})
	}
}

// A start right after a stop waits for the socket-post-stop-command, which
// may remove the socket's file: the new one.
func TestStartWaitsForSocketPostStop(t *testing.T) {
	set, _ := newTestSet()
	s, sock, _ := hookedSocket(t, set, "/bin/sleep", "60")
	gate := filepath.Join(t.TempDir(), "gate")
	s.Record().SetSocketOptions(SocketOptions{PostStop: []string{"/bin/sh", "-c",
		`until test -e "$1"; do sleep 0.01; done; rm -f "$2"`, "sh", gate, sock}})
	set.StartService(s)
	waitState(t, s, StateStarted, 20*time.Second)
	stopAndWait(t, set, s)
	set.StartService(s)
	if st := s.State(); st != StateStarting {
		t.Errorf("%v while the last stop's command runs, want STARTING", st)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if st := waitState(t, s, StateStarted, 20*time.Second); st != StateStarted {
		t.Fatalf("%v, want STARTED", st)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Errorf("the socket is gone: %v", err)
	}
	stopAndWait(t, set, s)
}

// The shutdown's final kill ends a command that runs beside the service.
func TestFinalKillEndsSocketPostStop(t *testing.T) {
	set, _ := newTestSet()
	s, _, _ := hookedSocket(t, set, "/bin/sleep", "60")
	s.Record().SetSocketOptions(SocketOptions{PostStop: []string{"/bin/sleep", "600"}})
	set.StartService(s)
	waitState(t, s, StateStarted, 20*time.Second)
	stopAndWait(t, set, s)
	h := s.socketHook.Load()
	if h.ended() {
		t.Fatal("the command does not run")
	}
	set.KillActiveServices()
	select {
	case <-h.done:
	case <-time.After(20 * time.Second):
		t.Error("the command outlives the final kill")
	}
}

// The commands get slinit's environment and nothing of the service.
func TestSocketHookEnvironment(t *testing.T) {
	set, _ := newTestSet()
	s, _, _ := hookedSocket(t, set, "/bin/sleep", "60")
	set.GlobalSetEnv("SOCKHOOK_GLOBAL", "1")
	s.Record().SetEnvVar("SOCKHOOK_SERVICE", "1")
	env := strings.Join(s.socketHookEnv(), "\n") + "\n"
	if !strings.Contains(env, "\nSOCKHOOK_GLOBAL=1\n") || strings.Contains(env, "SOCKHOOK_SERVICE") {
		t.Error("wrong environment")
	}
}

// An unload waits for the socket-post-stop-command: a service loaded again
// under the name does not know of it, and lost its socket's file to it.
func TestNoUnloadWhileSocketPostStopRuns(t *testing.T) {
	log := &fmtLogger{}
	set := NewServiceSet(log)
	s, sock, _ := hookedSocket(t, set, "/bin/sleep", "60")
	gate := sock + ".go"
	o := SocketOptions{PostStop: []string{"/bin/sh", "-c", `until [ -e "$2" ]; do sleep 0.01; done; rm -f "$1"`, "sh", sock, gate}}
	s.Record().SetSocketOptions(o)
	set.StartService(s)
	mustState(t, s, StateStarted, 20*time.Second)
	stopAndWait(t, set, s)
	for range 3 {
		if set.UnloadServiceIfLone(s, nil) {
			t.Error("unloaded while the command runs")
			break
		}
	}
	if set.FindService("hooked", false) != nil {
		if _, infos := log.logged(); strings.Count(infos, "not unloaded: its socket-post-stop-command still runs") != 1 {
			t.Errorf("the reason is not logged once: %q", infos)
		}
		os.WriteFile(gate, nil, 0o600)
		<-s.socketHook.Load().done
		if !set.UnloadServiceIfLone(s, nil) {
			t.Error("not unloaded after the command has ended")
		}
	}

	n := NewProcessService(set, "hooked")
	set.AddService(n)
	n.SetCommand([]string{"/bin/sleep", "60"})
	n.Record().SetSocketDetails(sock, 0600, -1, -1)
	n.Record().SetSocketPaths([]string{sock})
	set.StartService(n)
	mustState(t, n, StateStarted, 20*time.Second)
	os.WriteFile(gate, nil, 0o600)
	<-s.socketHook.Load().done
	if _, err := os.Lstat(sock); err != nil {
		t.Errorf("the new service's socket is gone: %v", err)
	}
	stopAndWait(t, set, n)
}

// socketHookTimeout is not the service's hook-timeout.
func TestSocketHookTimeoutMessage(t *testing.T) {
	old := socketHookTimeout.Swap(int64(20 * time.Millisecond))
	t.Cleanup(func() { socketHookTimeout.Store(old) })
	set, _ := newTestSet()
	s, _, _ := hookedSocket(t, set, "/bin/sleep", "60")
	err := s.runSocketHook(t.Context(), []string{"/bin/sleep", "60"}, "socket-pre-start-command")
	if err == nil || !strings.Contains(err.Error(), "timed out after 20ms") || strings.Contains(err.Error(), "hook-timeout") {
		t.Errorf("got %v", err)
	}
}
