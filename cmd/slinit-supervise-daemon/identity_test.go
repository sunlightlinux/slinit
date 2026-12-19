package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func identityOf(t *testing.T, pid int) procIdentity {
	t.Helper()
	_, start, _, err := procStat(pid)
	if err != nil {
		t.Fatal(err)
	}
	return procIdentity{pid: pid, start: start}
}

// The daemon is reaped the moment it exits, and its pid can be another
// process's before the schedule's next signal.
func TestRunScheduleDoesNotSignalAReusedPid(t *testing.T) {
	victim, exited := unrelatedProcess(t)
	old := identityOf(t, victim)
	old.start-- // the daemon that had this pid before
	if !runSchedule(old, []Step{{Signal: syscall.SIGKILL, Timeout: time.Second}}) {
		t.Error("a daemon that is gone was not reported as stopped")
	}
	if err := old.signal(syscall.SIGKILL); err != syscall.ESRCH {
		t.Errorf("signal: %v, want ESRCH", err)
	}
	assertNotSignalled(t, "a schedule for the pid's former owner", exited)
}

// A respawn that cannot exec, the binary being replaced by an upgrade,
// is a crash like another and not the end of the supervisor.
func TestRespawnSurvivesAMissingBinary(t *testing.T) {
	bin := buildBinary(t)
	dir := t.TempDir()
	daemon, pidfile, marker := filepath.Join(dir, "daemon"), filepath.Join(dir, "svc.pid"), filepath.Join(dir, "back")
	// It stays until the test has seen its pidfile, then removes itself.
	script := "#!/bin/sh\nwhile [ ! -e " + dir + "/go ]; do sleep 0.02; done\nrm " + daemon + "\nexit 1\n"
	if err := os.WriteFile(daemon, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	super, _ := startSupervised(t, bin, pidfile, "--exec", daemon, "--respawn-max", "0", "--respawn-delay-step", "0")
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// Gone once the respawn has failed.
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(pidfile + ".daemon"); os.IsNotExist(err) {
			break
		}
		if time.Now().After(end) {
			t.Fatal("no respawn was tried")
		}
	}
	script = "#!/bin/sh\necho > " + marker + "\nexec sleep 60\n"
	if err := os.WriteFile(daemon+".new", []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(daemon+".new", daemon); err != nil {
		t.Fatal(err)
	}
	waitFile(t, marker)
	if !processAlive(super) {
		t.Error("the supervisor is gone")
	}
	if code, out := runBin(t, bin, nil, "svc", "--stop", "--pidfile", pidfile); code != exitOK {
		t.Errorf("--stop: exit %d: %s", code, out)
	}
}
