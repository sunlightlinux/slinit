package service

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/nstest"
	"github.com/sunlightlinux/slinit/pkg/process"
)

func buildRunner(t *testing.T) string {
	t.Helper()
	gobin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not in PATH")
	}
	runner := filepath.Join(worldWritableDir(t), "slinit-runner")
	build := exec.Command(gobin, "build", "-o", runner, "../../cmd/slinit-runner")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build runner: %v\n%s", err, out)
	}
	return runner
}

// textLogger keeps what was logged, as it reads.
type textLogger struct{ testLogger }

func (l *textLogger) Error(format string, args ...interface{}) {
	l.testLogger.Error("%s", "")
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors[len(l.errors)-1] = fmt.Sprintf(format, args...)
}

func (l *textLogger) lines() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.errors)
}

// waitUnder waits for cond, which is called with queueMu held.
func waitUnder(t *testing.T, set *ServiceSet, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		set.queueMu.Lock()
		ok := cond()
		set.queueMu.Unlock()
		if ok {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
	}
}

// leased makes a program whose exec does not get on until release: this
// process has a lease on the file.
func leased(t *testing.T, text string) (path string, release func()) {
	t.Helper()
	signal.Ignore(syscall.SIGIO)
	path = filepath.Join(worldWritableDir(t), "prog")
	if err := os.WriteFile(path, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_WRLCK); err != nil {
		f.Close()
		t.Skipf("no lease: %v", err)
	}
	released := false
	release = func() {
		if !released {
			released = true
			// A child before its exec has the descriptor too.
			_, _ = unix.FcntlInt(f.Fd(), unix.F_SETLEASE, unix.F_UNLCK)
			f.Close()
		}
	}
	t.Cleanup(release)
	return path, release
}

// startWithin starts svc and fails when that is still not done after a
// while, as when slinit waits for the exec.
func startWithin(t *testing.T, set *ServiceSet, svc Service, release func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { set.StartService(svc); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		release()
		<-done
		t.Fatal("starting the service waits for its exec")
	}
}

func runAsService(t *testing.T, cmd ...string) (*ServiceSet, *textLogger, *ProcessService) {
	lg := &textLogger{}
	set := NewServiceSet(lg)
	set.SetRunnerPath(buildRunner(t))
	svc := NewProcessService(set, "p")
	svc.SetCommand(cmd)
	svc.SetRunAs(1, 1)
	set.AddService(svc)
	t.Cleanup(func() {
		set.StopService(svc)
		waitForState(t, svc, StateStopped, 10*time.Second)
	})
	return set, lg, svc
}

// A service is STARTED once its command runs; what goes with that (the
// post-start-command) comes then as well.
func TestRunAsIsStartedOnceItRuns(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	prog, release := leased(t, "#!/bin/sh\nexec sleep 1000\n")
	set, _, svc := runAsService(t, prog)
	after := filepath.Join(worldWritableDir(t), "after")
	svc.SetPostStartCommand([]string{"/bin/sh", "-c", "echo yes > " + after})
	startWithin(t, set, svc, release)
	if st := svc.State(); st != StateStarting {
		t.Errorf("%v before the command runs, want STARTING", st)
	}
	if _, err := os.Stat(after); err == nil {
		t.Error("post-start-command ran before the command")
	}
	release()
	waitUnder(t, set, "started", func() bool { return svc.State() == StateStarted && svc.PID() > 0 })
	if got := waitForFile(after); got != "yes" {
		t.Errorf("post-start-command left %q", got)
	}
}

func TestRunAsStartTimeoutBeforeItRuns(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	prog, release := leased(t, "#!/bin/sh\nexec sleep 1000\n")
	set, lg, svc := runAsService(t, prog)
	svc.SetStartTimeout(200 * time.Millisecond)
	startWithin(t, set, svc, release)
	waitUnder(t, set, "timed out", func() bool { return svc.StopReason() == ReasonTimedOut })
	release()
	waitUnder(t, set, "stopped", func() bool { return svc.State() == StateStopped })
	if slices.Contains(lg.started, "p") {
		t.Error("reported as started")
	}
}

func TestRunAsStopBeforeItRuns(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	prog, release := leased(t, "#!/bin/sh\nexec sleep 1000\n")
	set, lg, svc := runAsService(t, prog)
	startWithin(t, set, svc, release)
	set.StopService(svc)
	release()
	waitUnder(t, set, "stopped", func() bool { return svc.State() == StateStopped && svc.PID() <= 0 })
	if slices.Contains(lg.started, "p") {
		t.Error("reported as started")
	}
}

// A command that cannot be run is the same failure through the runner as
// from a direct fork: log, state, reason, exit status.
func TestRunAsExecFailureIsTheSame(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	runner := buildRunner(t)
	plain := filepath.Join(worldWritableDir(t), "plain")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(worldWritableDir(t), "ran")
	mark := []string{"/bin/sh", "-c", "echo >> " + ran}
	kinds := map[string]func(*ServiceSet, []string) Service{
		"process": func(set *ServiceSet, cmd []string) Service {
			s := NewProcessService(set, "p")
			s.SetCommand(cmd)
			s.SetRunAs(1, 1)
			s.SetPostStartCommand(mark)
			return s
		},
		"process with readiness": func(set *ServiceSet, cmd []string) Service {
			s := NewProcessService(set, "p")
			s.SetCommand(cmd)
			s.SetRunAs(1, 1)
			s.SetReadyNotification(3, "")
			return s
		},
		"scripted": func(set *ServiceSet, cmd []string) Service {
			s := NewScriptedService(set, "p")
			s.SetStartCommand(cmd)
			s.SetRunAs(1, 1)
			return s
		},
		"bgprocess": func(set *ServiceSet, cmd []string) Service {
			s := NewBGProcessService(set, "p")
			s.SetCommand(cmd)
			s.SetRunAs(1, 1)
			s.SetPIDFile(filepath.Join(t.TempDir(), "pid"))
			return s
		},
	}
	for kind, make := range kinds {
		for _, cmd := range []string{"/nonexistent/prog", plain, "no-such-command-here"} {
			t.Run(kind+" "+filepath.Base(cmd), func(t *testing.T) {
				outcome := func(runner string) string {
					lg := &textLogger{}
					set := NewServiceSet(lg)
					set.SetRunnerPath(runner)
					svc := make(set, []string{cmd})
					set.AddService(svc)
					set.StartService(svc)
					var out string
					waitUnder(t, set, "failed", func() bool {
						out = fmt.Sprintf("%v %v %+v %v", svc.State(), svc.Record().StopReason(),
							svc.GetExitStatus(), svc.Record().IsFailed())
						return svc.State() == StateStopped && svc.Record().IsFailed()
					})
					var lines []string
					for _, l := range lg.lines() {
						if !strings.Contains(l, "slinit-runner") {
							lines = append(lines, l)
						}
					}
					return out + "\n" + strings.Join(lines, "\n")
				}
				if direct, through := outcome(""), outcome(runner); direct != through {
					t.Errorf("directly:\n%s\nthrough the runner:\n%s", direct, through)
				}
			})
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("post-start-command ran for a command that did not")
	}
}

// A smooth recovery whose command has gone is a failed recovery, as it is
// with a direct fork.
func TestRunAsSmoothRecoveryExecFailure(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	prog := filepath.Join(worldWritableDir(t), "prog")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nexec sleep 1000\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	set, lg, svc := runAsService(t, prog)
	svc.SetSmoothRecovery(true)
	set.StartService(svc)
	waitUnder(t, set, "started", func() bool { return svc.State() == StateStarted && svc.PID() > 0 })
	first := lockedPID(set, svc)
	syscall.Kill(first, syscall.SIGKILL)
	waitUnder(t, set, "recovered", func() bool {
		return svc.State() == StateStarted && svc.PID() > 0 && svc.PID() != first && !svc.execPending
	})
	second := lockedPID(set, svc)
	if err := os.Remove(prog); err != nil {
		t.Fatal(err)
	}
	syscall.Kill(second, syscall.SIGKILL)
	waitUnder(t, set, "stopped", func() bool { return svc.State() == StateStopped })
	if all := strings.Join(lg.lines(), "\n"); !strings.Contains(all, "smooth recovery failed") ||
		!strings.Contains(all, "no such file or directory") {
		t.Errorf("logged:\n%s", all)
	}
}

// A hook or check as another user goes through the runner too.
func TestRunAsHookDoesNotWaitForTheExec(t *testing.T) {
	if !nstest.AsRoot(t, nstest.Opts{IDs: true}) {
		return
	}
	process.SetAdhocRunner(buildRunner(t))
	defer process.SetAdhocRunner("")
	prog, release := leased(t, "#!/bin/sh\nid -u > \"$1\"\n")
	out := filepath.Join(worldWritableDir(t), "out")
	set, _ := newTestSet()
	s := NewProcessService(set, "p")
	s.SetRunAs(1, 1)
	cr := NewCronRunner(s, []string{prog, out}, time.Hour, 0, "", set.logger)
	ended := make(chan error, 1)
	go func() { ended <- cr.executeCommand() }()
	release()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if got := waitForFile(out); got != "1" {
		t.Errorf("ran as uid %q", got)
	}
}
