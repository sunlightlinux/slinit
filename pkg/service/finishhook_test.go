package service

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// finishReport is a finish-command that appends its two arguments and the
// three result variables to dir/log.
func finishReport(dir string) []string {
	return []string{"/bin/sh", "-c",
		`echo "finish:$1:$2:$SERVICE_RESULT:${EXIT_CODE-unset}:${EXIT_STATUS-unset}" >> ` + filepath.Join(dir, "log"), "sh"}
}

func logTo(dir, word string) []string {
	return []string{"/bin/sh", "-c", "echo " + word + " >> " + filepath.Join(dir, "log")}
}

// A scripted service runs its finish-command once for each launch of its
// command, after the stop-command or the failed start, before STOPPED,
// with the result systemd gives a oneshot's ExecStopPost=.
func TestScriptedFinishCommand(t *testing.T) {
	sh := func(s string) []string { return []string{"/bin/sh", "-c", s} }
	for _, c := range []struct {
		name  string
		setup func(dir string, s *ScriptedService)
		stop  bool // the start succeeds, and is stopped
		log   string
	}{
		{"stopped", nil, true, "start stop finish:0:0:success:exited:0"},
		{"no stop-command", func(_ string, s *ScriptedService) { s.SetStopCommand(nil) },
			true, "start finish:0:0:success:exited:0"},
		{"stop-command failed", func(_ string, s *ScriptedService) { s.SetStopCommand(sh("exit 4")) },
			true, "start finish:0:0:exit-code:exited:0"},
		{"start failed", func(_ string, s *ScriptedService) { s.SetStartCommand(sh("exit 3")) },
			false, "finish:3:0:exit-code:exited:3"},
		{"start failed, failure-conditions none", func(_ string, s *ScriptedService) {
			s.SetStartCommand(sh("exit 3"))
			s.SetFailureConditions(FailureConditions{Primary: FailNever})
		}, false, "finish:3:0:success:exited:3"},
		// systemd's clean signals are a daemon's, not a command's.
		{"start killed", func(_ string, s *ScriptedService) { s.SetStartCommand(sh("kill -TERM $$")) },
			false, "finish:-1:15:signal:killed:TERM"},
		{"start timed out", func(_ string, s *ScriptedService) {
			s.SetStartCommand([]string{"/bin/sleep", "60"})
			s.SetStopCommand(nil)
			s.SetStartTimeout(100 * time.Millisecond)
		}, false, "finish:-1:2:timeout:killed:INT"},
		{"not executable", func(dir string, s *ScriptedService) { s.SetStartCommand([]string{dir + "/none"}) }, false, ""},
		{"no command", func(_ string, s *ScriptedService) { s.SetStartCommand(nil) },
			true, "stop finish:-1:0:success:unset:unset"},
		{"finish-command fails", func(dir string, s *ScriptedService) {
			s.SetFinishCommand(sh("echo ran >> " + filepath.Join(dir, "log") + "; exit 7"))
		}, true, "start stop ran"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			set, _ := newTestSet()
			s := NewScriptedService(set, "fin")
			s.SetStartCommand(logTo(dir, "start"))
			s.SetStopCommand(logTo(dir, "stop"))
			s.SetFinishCommand(finishReport(dir))
			if c.setup != nil {
				c.setup(dir, s)
			}
			set.AddService(s)
			set.StartService(s)
			if c.stop {
				mustReachState(t, s, StateStarted)
				set.StopService(s)
			} else if c.log == "" {
				time.Sleep(200 * time.Millisecond)
			}
			mustReachState(t, s, StateStopped)
			if got := strings.Join(readLog(dir), " "); got != c.log {
				t.Errorf("ran %q, want %q", got, c.log)
			}
			if set.StopService(s); s.stateHookRunning() || s.finishDue {
				t.Error("a finish-command is still owed")
			}
		})
	}
}

// While it runs, the service is STOPPING with queueMu free, a second stop
// changes nothing, and a start follows it.
func TestScriptedStartDuringFinish(t *testing.T) {
	dir := t.TempDir()
	set, _ := newTestSet()
	s := NewScriptedService(set, "fin")
	s.SetStartCommand(logTo(dir, "start"))
	s.SetStopCommand(logTo(dir, "stop"))
	s.SetFinishCommand(markerHook(dir, "finish", "1; echo done >> "+filepath.Join(dir, "log")))
	set.AddService(s)
	set.StartService(s)
	mustReachState(t, s, StateStarted)
	set.StopService(s)
	if waitForFileWithin(filepath.Join(dir, "finish"), 5*time.Second) == "" {
		t.Fatal("finish-command did not run")
	}
	requireQueueMuFree(t, set, "finish-command")
	if s.State() != StateStopping || s.RunningStateHook() != "finish-command" {
		t.Fatalf("state %v, hook %q", s.State(), s.RunningStateHook())
	}
	set.StopService(s)
	// A transition looked at again, or an end reported twice, neither runs
	// the stop-command again nor ends the stop under the hook.
	set.queueMu.Lock()
	s.ExecuteTransition()
	s.Stopped()
	st := s.state.Load()
	set.queueMu.Unlock()
	if st != StateStopping {
		t.Errorf("state %v under the finish-command", st)
	}
	set.StartService(s)
	mustReachState(t, s, StateStarted)
	if got := strings.Join(readLog(dir), " "); got != "start stop finish done start" {
		t.Errorf("ran %q, want the start after the finish-command", got)
	}
	set.StopService(s)
	mustReachState(t, s, StateStopped)
}

// The shutdown's kill ends a finish-command that runs, and none starts
// after it.
func TestFinishCommandAndTheFinalKill(t *testing.T) {
	dir := t.TempDir()
	set, _ := newTestSet()
	s := NewScriptedService(set, "fin")
	s.SetStartCommand(logTo(dir, "start"))
	s.SetFinishCommand(markerHook(dir, "finish", "60"))
	s.SetHookTimeout(time.Minute)
	set.AddService(s)
	set.StartService(s)
	mustReachState(t, s, StateStarted)
	set.StopService(s)
	if waitForFileWithin(filepath.Join(dir, "finish"), 5*time.Second) == "" {
		t.Fatal("finish-command did not run")
	}
	set.KillActiveServices()
	mustReachState(t, s, StateStopped)
	set.StartService(s)
	mustReachState(t, s, StateStarted)
	set.StopService(s)
	mustReachState(t, s, StateStopped)
	if got := strings.Join(readLog(dir), " "); got != "start finish start" {
		t.Errorf("ran %q, want no finish-command after the final kill", got)
	}
}

// hook-timeout ends one that hangs.
func TestScriptedFinishCommandTimeout(t *testing.T) {
	set, logger := newTestSet()
	s := NewScriptedService(set, "fin")
	s.SetStartCommand([]string{"/bin/true"})
	s.SetFinishCommand([]string{"/bin/sh", "-c", "sleep 60"})
	s.SetHookTimeout(200 * time.Millisecond)
	set.AddService(s)
	set.StartService(s)
	mustReachState(t, s, StateStarted)
	set.StopService(s)
	mustReachState(t, s, StateStopped)
	logger.mu.Lock()
	defer logger.mu.Unlock()
	if !strings.Contains(strings.Join(logger.errors, "\n"), "finish-command failed") {
		t.Errorf("errors %q", logger.errors)
	}
}

// A bgprocess's runs after its stop, before a restart of a daemon that
// died, smooth recovery included, and after a launcher that failed.
func TestBGProcessFinishCommand(t *testing.T) {
	start := func(t *testing.T, setup func(dir string, s *BGProcessService)) (*ServiceSet, *BGProcessService, string, string) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "pid")
		set, _ := newTestSet()
		s := NewBGProcessService(set, "bgfin")
		s.SetCommand([]string{"/bin/sh", "-c", "echo start >> " + filepath.Join(dir, "log") + "; sleep 300 & echo $! > " + pidFile})
		s.SetPIDFile(pidFile)
		s.SetFinishCommand(finishReport(dir))
		setup(dir, s)
		set.AddService(s)
		set.StartService(s)
		return set, s, dir, pidFile
	}
	const fin = "finish:-1:0:success:unset:unset"
	t.Run("stop", func(t *testing.T) {
		set, s, dir, _ := start(t, func(dir string, s *BGProcessService) {})
		mustReachState(t, s, StateStarted)
		set.StopService(s)
		mustReachState(t, s, StateStopped)
		if got := strings.Join(readLog(dir), " "); got != "start "+fin {
			t.Errorf("ran %q", got)
		}
	})
	t.Run("launcher failed", func(t *testing.T) {
		_, s, dir, _ := start(t, func(dir string, s *BGProcessService) { s.SetCommand([]string{"/bin/sh", "-c", "exit 3"}) })
		for end := time.Now().Add(5 * time.Second); len(readLog(dir)) == 0 && time.Now().Before(end); {
			time.Sleep(20 * time.Millisecond)
		}
		mustReachState(t, s, StateStopped)
		if got := strings.Join(readLog(dir), " "); got != "finish:3:0:exit-code:exited:3" {
			t.Errorf("ran %q", got)
		}
	})
	for _, smooth := range []bool{false, true} {
		t.Run("daemon died, smooth "+map[bool]string{false: "no", true: "yes"}[smooth], func(t *testing.T) {
			set, s, dir, pidFile := start(t, func(dir string, s *BGProcessService) {
				s.SetAutoRestart(RestartAlways)
				s.SetSmoothRecovery(smooth)
				s.SetRestartDelay(50 * time.Millisecond)
			})
			mustReachState(t, s, StateStarted)
			t.Cleanup(func() { stopBGTestService(t, set, s, pidFile) })
			first := waitForDaemonPID(t, pidFile, 0, 5*time.Second)
			if err := syscall.Kill(first, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			if waitForDaemonPID(t, pidFile, first, 10*time.Second) == 0 {
				t.Fatal("not restarted")
			}
			mustReachState(t, s, StateStarted)
			if got := strings.Join(readLog(dir), " "); got != "start "+fin+" start" {
				t.Errorf("ran %q, want the finish-command between the two", got)
			}
		})
	}
	// A stop asked for while a smooth recovery's finish-command runs is
	// done once that is, and launches no daemon.
	t.Run("stop during a smooth recovery's", func(t *testing.T) {
		set, s, dir, pidFile := start(t, func(dir string, s *BGProcessService) {
			s.SetAutoRestart(RestartAlways)
			s.SetSmoothRecovery(true)
			s.SetFinishCommand(markerHook(dir, "finish", "1"))
		})
		mustReachState(t, s, StateStarted)
		if err := syscall.Kill(waitForDaemonPID(t, pidFile, 0, 5*time.Second), syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		if waitForFileWithin(filepath.Join(dir, "finish"), 5*time.Second) == "" {
			t.Fatal("finish-command did not run")
		}
		requireQueueMuFree(t, set, "finish-command")
		set.StopService(s)
		if s.State() != StateStopping {
			t.Errorf("state %v under the finish-command", s.State())
		}
		mustReachState(t, s, StateStopped)
		if got := strings.Join(readLog(dir), " "); got != "start finish" {
			t.Errorf("ran %q", got)
		}
	})
}

// It runs as the service's user, as root only with "+"
// (PermissionsStartOnly, "+" in the unit), on either type.
func TestFinishCommandRunsAsTheService(t *testing.T) {
	if !inRootUserNS(t) {
		return
	}
	for _, typ := range []string{"scripted", "bgprocess"} {
		for _, priv := range []bool{false, true} {
			dir := t.TempDir()
			for _, d := range []string{filepath.Dir(dir), dir} {
				if err := os.Chmod(d, 0o777); err != nil {
					t.Fatal(err)
				}
			}
			out, pidFile := filepath.Join(dir, "ids"), filepath.Join(dir, "pid")
			finish := []string{"/bin/sh", "-c", "echo $(id -u) $(id -g) $(id -G) > " + out, "sh"}
			set, _ := newTestSet()
			var svc Service
			if typ == "scripted" {
				s := NewScriptedService(set, "fin")
				s.SetStartCommand([]string{"/bin/true"})
				s.SetRunAs(65534, 65534)
				s.SetSupplementaryGroups([]uint32{65534, 7})
				s.SetFinishCommand(finish)
				s.privHooks.Finish = priv
				svc = s
			} else {
				s := NewBGProcessService(set, "fin")
				s.SetCommand([]string{"/bin/sh", "-c", "sleep 300 & echo $! > " + pidFile})
				s.SetPIDFile(pidFile)
				s.SetRunAs(65534, 65534)
				s.SetSupplementaryGroups([]uint32{65534, 7})
				s.SetFinishCommand(finish)
				s.privHooks.Finish = priv
				svc = s
			}
			set.AddService(svc)
			set.StartService(svc)
			mustReachState(t, svc, StateStarted)
			set.StopService(svc)
			mustReachState(t, svc, StateStopped)
			got, _ := os.ReadFile(out)
			want := "65534 65534 65534 7"
			if priv {
				want = "0 0"
			}
			if !strings.HasPrefix(string(got), want) {
				t.Errorf("%s, privileged %v: uid, gid, groups %q, want %q", typ, priv, got, want)
			}
		}
	}
}

// A stop asked for during a smooth recovery's finish-command waits for a
// hard dependent: the end of the command does not make the service
// STOPPED under it.
func TestBGProcessFinishDoesNotStopUnderADependent(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	set, _ := newTestSet()
	s, d := NewBGProcessService(set, "bgfin"), NewScriptedService(set, "dependent")
	s.SetCommand([]string{"/bin/sh", "-c", "sleep 300 & echo $! > " + pidFile})
	s.SetPIDFile(pidFile)
	s.SetAutoRestart(RestartAlways)
	s.SetSmoothRecovery(true)
	s.SetFinishCommand(markerHook(dir, "finish", "0.5"))
	d.SetStartCommand([]string{"/bin/true"})
	d.SetStopCommand([]string{"/bin/sleep", "2"})
	set.AddService(s)
	set.AddService(d)
	d.Record().AddDep(s, DepRegular)
	set.StartService(d)
	mustReachState(t, d, StateStarted)
	if err := syscall.Kill(waitForDaemonPID(t, pidFile, 0, 5*time.Second), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if waitForFileWithin(filepath.Join(dir, "finish"), 5*time.Second) == "" {
		t.Fatal("finish-command did not run")
	}
	set.StopService(d)
	set.StopService(s)
	for end := time.Now().Add(10 * time.Second); s.State() != StateStopped; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("service %v, dependent %v", s.State(), d.State())
		}
	}
	if d.State() != StateStopped {
		t.Errorf("STOPPED under a dependent that is %v", d.State())
	}
}

// slinitctl show names it, as for a process service.
func TestShowFinishCommandOfOtherTypes(t *testing.T) {
	set, _ := newTestSet()
	s, b := NewScriptedService(set, "s"), NewBGProcessService(set, "b")
	s.SetFinishCommand([]string{"/bin/fin", "x"})
	b.SetFinishCommand([]string{"/bin/fin", "x"})
	for _, svc := range []Service{s, b} {
		_, kv := showKV(t, svc)
		wantKV(t, kv, map[string]string{"ExecStopPost": "/bin/fin x"})
	}
}
