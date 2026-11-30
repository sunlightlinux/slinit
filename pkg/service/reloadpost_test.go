package service

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
)

// reloadRig is a running process service whose reload-command and
// reload-post-command (when given) append "cmd $MAINPID" and
// "post $MAINPID" to a log.
func reloadRig(t *testing.T, reloadCmd, postCmd string, sig syscall.Signal) (*ServiceSet, *ProcessService, string) {
	t.Helper()
	set, _ := newTestSet()
	log := t.TempDir() + "/log"
	s := NewProcessService(set, "d")
	s.SetCommand([]string{"/bin/sleep", "60"})
	s.autoRestart = RestartNever
	if reloadCmd != "" {
		s.SetReloadCommand([]string{"/bin/sh", "-c", reloadCmd + "; echo cmd $MAINPID >> " + log})
	}
	if postCmd != "" {
		s.SetReloadPostCommand([]string{"/bin/sh", "-c", "echo post $MAINPID >> " + log + "; " + postCmd})
	}
	s.Record().SetReloadSignal(sig)
	set.AddService(s)
	set.StartService(s)
	t.Cleanup(func() { set.StopService(s) })
	if got := waitState(t, s, StateStarted, 3*time.Second); got != StateStarted {
		t.Fatalf("d %v", got)
	}
	return set, s, log
}

func readPostLog(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

// The post command runs after the reload-command, with $MAINPID, and
// the reload succeeds.
func TestReloadPostAfterTheCommand(t *testing.T) {
	set, s, log := reloadRig(t, "true", "true", 0)
	out, err := set.ReloadSignal(s)
	if out != ReloadDone || err != nil {
		t.Fatalf("reload: %v %v", out, err)
	}
	pid := strconv.Itoa(s.PID())
	if got, want := readPostLog(log), "cmd "+pid+"\npost "+pid; got != want {
		t.Errorf("log %q, want %q", got, want)
	}
}

// After the reload-signal too, when that is the whole reload.
func TestReloadPostAfterTheSignal(t *testing.T) {
	set, s, log := reloadRig(t, "", "true", syscall.SIGCONT)
	if out, err := set.ReloadSignal(s); out != ReloadDone || err != nil {
		t.Fatalf("reload: %v %v", out, err)
	}
	if got := readPostLog(log); got != "post "+strconv.Itoa(s.PID()) {
		t.Errorf("log %q", got)
	}
}

// A reload that failed runs no post command (systemd runs it only after
// a successful one).
func TestReloadPostNotAfterAFailedReload(t *testing.T) {
	set, s, log := reloadRig(t, "exit 1", "true", 0)
	if out, err := set.ReloadSignal(s); out != ReloadFailed || err == nil {
		t.Fatalf("reload: %v %v, want failed", out, err)
	}
	if got := readPostLog(log); got != "" {
		t.Errorf("log %q, want nothing", got)
	}
}

// The post command's failure is the reload's.
func TestReloadPostFailureFailsTheReload(t *testing.T) {
	set, s, _ := reloadRig(t, "true", "exit 3", 0)
	out, err := set.ReloadSignal(s)
	if out != ReloadFailed || err == nil || !strings.Contains(err.Error(), "reload-post-command exited 3") {
		t.Fatalf("reload: %v %v, want failed by reload-post-command exited 3", out, err)
	}
}

// With nothing to reload with, the reload is refused and the post
// command does not run.
func TestReloadPostAloneIsNoReload(t *testing.T) {
	set, s, log := reloadRig(t, "", "true", 0)
	if out, _ := set.ReloadSignal(s); out != ReloadNotConfigured {
		t.Fatalf("reload: %v, want not configured", out)
	}
	if got := readPostLog(log); got != "" {
		t.Errorf("log %q, want nothing", got)
	}
}

// With reload-notify the reload is over when the service says so: the
// post command waits for its READY=1.
func TestReloadPostWaitsForReloadNotify(t *testing.T) {
	set, s, log := reloadRig(t, "", "true", syscall.SIGCONT)
	rec := s.Record()
	rec.SetReloadNotify(true)
	if out, err := set.ReloadSignal(s); out != ReloadDone || err != nil {
		t.Fatalf("reload: %v %v", out, err)
	}
	time.Sleep(200 * time.Millisecond)
	if got := readPostLog(log); got != "" {
		t.Fatalf("post ran before READY=1: %q", got)
	}
	rec.handleNotify(process.NotifyMessage{Reloading: true, MonotonicUSec: uint64(rec.reloadBegin.Load()) + 1}, nil)
	time.Sleep(200 * time.Millisecond)
	if got := readPostLog(log); got != "" {
		t.Fatalf("post ran on RELOADING=1: %q", got)
	}
	rec.handleNotify(process.NotifyMessage{Ready: true}, nil)
	deadline := time.Now().Add(3 * time.Second)
	for readPostLog(log) == "" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := readPostLog(log); got != "post "+strconv.Itoa(s.PID()) {
		t.Errorf("log %q after READY=1", got)
	}
}

func TestReloadPostShow(t *testing.T) {
	set, _ := newTestSet()
	p := NewProcessService(set, "p")
	p.SetReloadPostCommand([]string{"/bin/true", "x"})
	b := NewBGProcessService(set, "b")
	b.SetReloadCommand([]string{"/bin/true"})
	b.SetReloadPostCommand([]string{"/bin/false"})
	b.Record().SetPrivilegedHooks(PrivilegedHooks{ReloadPost: true})
	sc := NewScriptedService(set, "sc")
	sc.SetReloadPostCommand([]string{"/bin/echo"})
	_, kv := showKV(t, p)
	wantKV(t, kv, map[string]string{"ExecReloadPost": "/bin/true x"})
	_, kv = showKV(t, b)
	wantKV(t, kv, map[string]string{"ExecReload": "/bin/true", "ExecReloadPost": "+/bin/false"})
	_, kv = showKV(t, sc)
	wantKV(t, kv, map[string]string{"ExecReloadPost": "/bin/echo"})
}

// notifyRig is a reload-notify service that logs "sig" when its
// reload-signal (USR1) reaches it, with a slow reload-command and a post
// command that logs "post".
func notifyRig(t *testing.T, reloadCmd string) (*ServiceSet, *ProcessService, string) {
	t.Helper()
	set, _ := newTestSet()
	log := t.TempDir() + "/log"
	s := NewProcessService(set, "n")
	s.SetCommand([]string{"/bin/sh", "-c", "trap 'echo sig >> " + log + "' USR1; while :; do sleep 0.1; done"})
	s.autoRestart = RestartNever
	s.SetReloadCommand([]string{"/bin/sh", "-c", reloadCmd})
	s.SetReloadPostCommand([]string{"/bin/sh", "-c", "echo post >> " + log})
	s.Record().SetReloadSignal(syscall.SIGUSR1)
	s.Record().SetReloadNotify(true)
	set.AddService(s)
	set.StartService(s)
	t.Cleanup(func() { set.StopService(s) })
	waitState(t, s, StateStarted, 3*time.Second)
	time.Sleep(200 * time.Millisecond) // the trap is set
	return set, s, log
}

// notifyDuring sends what the service would while its reload-command
// still runs.
func notifyDuring(rec *ServiceRecord, ready bool) {
	go func() {
		time.Sleep(250 * time.Millisecond)
		rec.handleNotify(process.NotifyMessage{Reloading: true, Ready: ready,
			MonotonicUSec: uint64(rec.reloadBegin.Load()) + 1}, nil)
	}()
}

// The service reports the whole reload while a reload-command that then
// fails still runs: the reload failed, and no post command runs (systemd
// runs ExecReloadPost= only once ExecReload= has succeeded).
func TestReloadPostNotDuringAFailingCommand(t *testing.T) {
	set, s, log := notifyRig(t, "sleep 0.6; exit 1")
	notifyDuring(s.Record(), true)
	if out, err := set.ReloadSignal(s); out != ReloadFailed {
		t.Fatalf("reload: %v %v, want failed", out, err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := readPostLog(log); got != "" {
		t.Errorf("log %q, want nothing", got)
	}
}

// Reported while a reload-command that succeeds runs: the post command
// runs once, after it, and the signal is not sent, as in systemd.
func TestReloadPostAfterACommandTheServiceReportedDuring(t *testing.T) {
	set, s, log := notifyRig(t, "sleep 0.6")
	notifyDuring(s.Record(), true)
	if out, err := set.ReloadSignal(s); out != ReloadDone || err != nil {
		t.Fatalf("reload: %v %v", out, err)
	}
	time.Sleep(400 * time.Millisecond)
	if got := readPostLog(log); got != "post" {
		t.Errorf("log %q, want only post", got)
	}
}

// Only RELOADING=1 during the command: no signal, and the READY=1 that
// follows runs the post command.
func TestReloadPostAfterReadyFollowingTheCommand(t *testing.T) {
	set, s, log := notifyRig(t, "sleep 0.6")
	rec := s.Record()
	notifyDuring(rec, false)
	if out, err := set.ReloadSignal(s); out != ReloadDone || err != nil {
		t.Fatalf("reload: %v %v", out, err)
	}
	time.Sleep(300 * time.Millisecond)
	if got := readPostLog(log); got != "" {
		t.Fatalf("log %q before READY=1", got)
	}
	rec.handleNotify(process.NotifyMessage{Ready: true}, nil)
	deadline := time.Now().Add(3 * time.Second)
	for readPostLog(log) == "" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if got := readPostLog(log); got != "post" {
		t.Errorf("log %q, want only post", got)
	}
}
