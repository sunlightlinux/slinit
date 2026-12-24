package service

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunlightlinux/slinit/pkg/process"
	"golang.org/x/sys/unix"
)

// mainPIDHelper runs as a test service (SLINIT_MAINPID_HELPER=<mode>).
//
//	launcher   forks a daemon (mode daemon), in its own process group,
//	           or with SLINIT_MAINPID_SETSID in a session of its own;
//	           sends MAINPID=<daemon> and READY=1 and exits, at once
//	           (in its group) or after a barrier (in its session);
//	           SLINIT_MAINPID_WAIT=file: not before file exists
//	daemon     waits for the file $SLINIT_MAINPID_GO, then exits 7;
//	           with SLINIT_MAINPID_WORKER it first starts a sleep 300
//	           worker and writes its pid to $SLINIT_MAINPID_GO.worker
//	name       sends MAINPID=$SLINIT_MAINPID_TARGET and READY=1, then
//	           stays
//	selfname   forks a daemon (mode daemonself) and stays; the daemon
//	           sends MAINPID=<itself> and READY=1, and with
//	           SLINIT_MAINPID_BACK, 300ms later, MAINPID=<its parent>
//	           (selfname with SLINIT_MAINPID_WAIT: once that file is
//	           there, the parent sends MAINPID=<itself>)
//	joiner     joins process group $SLINIT_MAINPID_PGID, then sends
//	           READY=1 and MAINPID=<itself>
//	access     sends NOTIFYACCESS=none (the first time only), then
//	           READY=1, and stays
func mainPIDHelper(mode string) {
	switch mode {
	case "launcher":
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "SLINIT_MAINPID_HELPER=daemon")
		if os.Getenv("SLINIT_MAINPID_SETSID") != "" {
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		}
		if err := cmd.Start(); err != nil {
			os.Exit(2)
		}
		if f := os.Getenv("SLINIT_MAINPID_WAIT"); f != "" {
			for _, err := os.Stat(f); err != nil; _, err = os.Stat(f) {
				time.Sleep(10 * time.Millisecond)
			}
		}
		notifySend("MAINPID=" + strconv.Itoa(cmd.Process.Pid) + "\nREADY=1")
		if os.Getenv("SLINIT_MAINPID_SETSID") != "" {
			// A daemon in a session of its own is the launcher's only
			// as its child: the launcher stays until slinit has read
			// the message, as sd_notify_barrier() and slinit-notify do.
			notifyBarrier()
		}
		os.Exit(0)
	case "daemon":
		if os.Getenv("SLINIT_MAINPID_WORKER") != "" {
			// A worker in the daemon's process group (or session),
			// which outlives the daemon unless slinit sweeps it.
			w := exec.Command("sleep", "300")
			if w.Start() == nil {
				_ = os.WriteFile(os.Getenv("SLINIT_MAINPID_GO")+".worker",
					[]byte(strconv.Itoa(w.Process.Pid)), 0o644)
			}
		}
		for {
			if _, err := os.Stat(os.Getenv("SLINIT_MAINPID_GO")); err == nil {
				os.Exit(7)
			}
			time.Sleep(20 * time.Millisecond)
		}
	case "name":
		notifySend("MAINPID=" + os.Getenv("SLINIT_MAINPID_TARGET") + "\nREADY=1")
		time.Sleep(time.Hour)
	case "selfname":
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "SLINIT_MAINPID_HELPER=daemonself")
		_ = cmd.Start()
		if f := os.Getenv("SLINIT_MAINPID_WAIT"); f != "" {
			for _, err := os.Stat(f); err != nil; _, err = os.Stat(f) {
				time.Sleep(10 * time.Millisecond)
			}
			notifySend("MAINPID=" + strconv.Itoa(os.Getpid()))
		}
		time.Sleep(time.Hour)
	case "daemonself":
		notifySend("MAINPID=" + strconv.Itoa(os.Getpid()) + "\nREADY=1")
		if os.Getenv("SLINIT_MAINPID_BACK") != "" {
			time.Sleep(300 * time.Millisecond)
			notifySend("MAINPID=" + strconv.Itoa(os.Getppid()))
		}
		time.Sleep(time.Hour)
	case "joiner":
		// Not the service's: joins its process group from outside.
		pg, _ := strconv.Atoi(os.Getenv("SLINIT_MAINPID_PGID"))
		if err := syscall.Setpgid(0, pg); err != nil {
			os.Exit(4)
		}
		notifySend("READY=1\nMAINPID=" + strconv.Itoa(os.Getpid()))
		notifyBarrier()
		os.Exit(0)
	case "access":
		if once := os.Getenv("SLINIT_MAINPID_GO") + ".once"; os.WriteFile(once, nil, 0o644) == nil {
			if _, err := os.Stat(once + "2"); err != nil {
				_ = os.WriteFile(once+"2", nil, 0o644)
				notifySend("NOTIFYACCESS=none")
				time.Sleep(200 * time.Millisecond)
			}
		}
		notifySend("READY=1")
		time.Sleep(time.Hour)
	}
	os.Exit(3)
}

func notifySend(msg string) {
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: os.Getenv("NOTIFY_SOCKET"), Net: "unixgram"})
	if err != nil {
		return
	}
	_, _ = c.Write([]byte(msg))
	c.Close()
}

// notifyBarrier is sd_notify_barrier(): BARRIER=1 with a pipe's write
// end, which slinit closes once it has handled what came before.
func notifyBarrier() {
	r, w, err := os.Pipe()
	if err != nil {
		return
	}
	defer r.Close()
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		w.Close()
		return
	}
	err = syscall.Sendmsg(fd, []byte("BARRIER=1"), syscall.UnixRights(int(w.Fd())),
		&syscall.SockaddrUnix{Name: os.Getenv("NOTIFY_SOCKET")}, 0)
	syscall.Close(fd)
	w.Close()
	if err != nil {
		return
	}
	_ = r.SetReadDeadline(time.Now().Add(5 * time.Second))
	var b [1]byte
	_, _ = r.Read(b[:])
}

func init() {
	if mode := os.Getenv("SLINIT_MAINPID_HELPER"); mode != "" {
		mainPIDHelper(mode)
	}
}

// mainPIDService is a sd-notify process service running the helper in
// mode; goFile is the daemon's cue to exit.
func mainPIDService(t *testing.T, set *ServiceSet, name, mode string, env ...string) (*ProcessService, string) {
	t.Helper()
	process.SetNotifySocketRoot(t.TempDir())
	goFile := t.TempDir() + "/go"
	argv := []string{"/usr/bin/env", "SLINIT_MAINPID_HELPER=" + mode, "SLINIT_MAINPID_GO=" + goFile}
	argv = append(argv, env...)
	svc := NewProcessService(set, name)
	svc.SetCommand(append(argv, os.Args[0]))
	svc.SetReadyNotificationSD(true)
	svc.SetStartTimeout(5 * time.Second)
	set.AddService(svc)
	t.Cleanup(func() {
		_ = os.WriteFile(goFile, nil, 0o644)
		set.StopService(svc)
		mustState(t, svc, StateStopped, 5*time.Second)
	})
	return svc, goFile
}

// asSubreaper makes the test process the subreaper slinit is as PID 1:
// the daemon a launcher leaves behind is re-parented to it.
func asSubreaper(t *testing.T) {
	t.Helper()
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Skipf("PR_SET_CHILD_SUBREAPER: %v", err)
	}
	t.Cleanup(func() { _ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0) })
}

// waitReparented waits until the launcher has exited and the daemon it
// left is the test process's child, which asSubreaper makes it: only then
// is the daemon's exit status the service's to collect. The launcher's
// leader thread shows as a zombie (procAlive false) while its other
// threads are still exiting, and until the last of them is gone the
// daemon is still the launcher's child: a daemon that dies then is
// reaped by nobody here, and its exit is reported as vanished.
func waitReparented(t *testing.T, launcher, daemon int) {
	t.Helper()
	self := os.Getpid()
	if !waitMP(t, 5*time.Second, func() bool { return !procAlive(launcher) && parentPID(daemon) == self }) {
		t.Fatalf("daemon %d not re-parented to the test process %d: its parent is %d (launcher %d alive: %v)",
			daemon, self, parentPID(daemon), launcher, procAlive(launcher))
	}
}

func procAlive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	i := strings.LastIndexByte(string(b), ')')
	return i < 0 || i+2 >= len(b) || b[i+2] != 'Z'
}

func waitMP(t *testing.T, within time.Duration, cond func() bool) bool {
	t.Helper()
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}

// mustMP is waitMP for a test that means nothing without cond.
func mustMP(t *testing.T, within time.Duration, what string, cond func() bool) {
	t.Helper()
	if !waitMP(t, within, cond) {
		t.Fatalf("not within %v: %s", within, what)
	}
}

func (l *testLogger) hasError(sub string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, e := range l.errors {
		if strings.Contains(e, sub) {
			return true
		}
	}
	return false
}

// The launcher reports the daemon it forked and exits at once: the
// service stays STARTED with the daemon as its main process, and the
// daemon's exit is the service's, with the daemon's exit status.
func TestMainPIDAdoptsForkedDaemon(t *testing.T) {
	asSubreaper(t)
	set, _ := newTestSet()
	svc, goFile := mainPIDService(t, set, "mpdaemon", "launcher")
	set.StartService(svc)
	if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	launcher := launchPIDOf(svc)
	if !waitMP(t, 3*time.Second, func() bool { return svc.PID() != launcher && svc.PID() > 0 }) {
		t.Fatalf("main pid still the launcher's (%d)", svc.PID())
	}
	daemon := svc.PID()
	// The launcher is gone; the service must not have taken that as its exit.
	waitReparented(t, launcher, daemon)
	time.Sleep(300 * time.Millisecond)
	if st, pid := svc.State(), svc.PID(); st != StateStarted || pid != daemon {
		t.Fatalf("after the launcher exited: state %v pid %d, want STARTED tracking %d", st, pid, daemon)
	}
	if !procAlive(daemon) {
		t.Fatalf("daemon %d not running", daemon)
	}
	// The daemon exits 7: the service is down, with that status.
	if err := os.WriteFile(goFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if st := waitForState(t, svc, StateStopped, 5*time.Second); st != StateStopped {
		t.Fatalf("state %v after the daemon exited, want STOPPED", st)
	}
	es := svc.GetExitStatus()
	if !es.HasStatus || !es.WaitStatus.Exited() || es.WaitStatus.ExitStatus() != 7 {
		t.Errorf("exit status %+v, want the daemon's exit code 7", es)
	}
	if svc.PID() != 0 {
		t.Errorf("pid %d after the exit", svc.PID())
	}
}

// A MAINPID= still queued when the launcher's exit is seen is handled
// before that exit, as systemd reads its notify socket before reaping:
// the exit is then the old main process's, and not the service's. The
// listener is held up (queueMu held for reading, which its handlers
// cannot take) until the launcher has sent the message and exited, and
// the exit reaches the monitor first.
func TestMainPIDSentJustBeforeExit(t *testing.T) {
	asSubreaper(t)
	set, _ := newTestSet()
	send := t.TempDir() + "/send"
	svc, _ := mainPIDService(t, set, "mpqueued", "launcher", "SLINIT_MAINPID_WAIT="+send)
	set.StartService(svc)
	if !waitMP(t, 5*time.Second, func() bool { return launchPIDOf(svc) > 0 }) {
		t.Fatal("not launched")
	}
	launcher := launchPIDOf(svc)
	set.queueMu.RLock()
	_ = os.WriteFile(send, nil, 0o644)
	gone := waitMP(t, 5*time.Second, func() bool { return !procAlive(launcher) })
	time.Sleep(200 * time.Millisecond) // the exit is reaped and on its way
	set.queueMu.RUnlock()
	if !gone {
		t.Fatal("the launcher did not exit")
	}
	if st := waitForState(t, svc, StateStarted, 3*time.Second); st != StateStarted {
		t.Fatalf("state %v: the launcher's exit was taken for the service's", st)
	}
	if pid := svc.PID(); pid == launcher || pid <= 0 {
		t.Fatalf("main pid %d, want the daemon", pid)
	}
}

// The restart policy applies to the adopted process's exit.
func TestMainPIDDaemonExitRestarts(t *testing.T) {
	asSubreaper(t)
	set, _ := newTestSet()
	svc, goFile := mainPIDService(t, set, "mprestart", "launcher")
	svc.SetAutoRestart(RestartOnFailure)
	svc.SetRestartDelay(50 * time.Millisecond)
	set.StartService(svc)
	if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	launcher := launchPIDOf(svc)
	mustMP(t, 3*time.Second, "the daemon adopted", func() bool { return svc.PID() != launcher && svc.PID() > 0 })
	daemon := svc.PID()
	waitReparented(t, launcher, daemon)
	runs := svc.startGen.Load()
	_ = os.WriteFile(goFile, nil, 0o644)
	// Exit 7 is a failure: a new launcher, then a new daemon. The new
	// daemon exits at once too (the cue file is there), perhaps before
	// its MAINPID= is read, which is then refused: look for the new run,
	// not for a pid that may be there for a moment only.
	if !waitMP(t, 5*time.Second, func() bool { return svc.startGen.Load() > runs }) {
		t.Fatalf("no restart after the daemon failed: state %v pid %d", svc.State(), svc.PID())
	}
	_ = os.Remove(goFile)
}

// Stopping the service signals the adopted daemon, not the launcher.
func TestMainPIDStopSignalsDaemon(t *testing.T) {
	for _, setsid := range []bool{false, true} {
		t.Run("setsid="+strconv.FormatBool(setsid), func(t *testing.T) {
			asSubreaper(t)
			set, _ := newTestSet()
			var env []string
			if setsid {
				env = append(env, "SLINIT_MAINPID_SETSID=1")
			}
			svc, _ := mainPIDService(t, set, "mpstop", "launcher", env...)
			set.StartService(svc)
			if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
				t.Fatalf("state %v, want STARTED", st)
			}
			launcher := launchPIDOf(svc)
			if !waitMP(t, 3*time.Second, func() bool { return svc.PID() != launcher && svc.PID() > 0 }) {
				t.Fatalf("not adopted: pid %d", svc.PID())
			}
			daemon := svc.PID()
			waitReparented(t, launcher, daemon)
			set.StopService(svc)
			if st := waitForState(t, svc, StateStopped, 5*time.Second); st != StateStopped {
				t.Fatalf("state %v after stop, want STOPPED", st)
			}
			if procAlive(daemon) {
				t.Errorf("daemon %d survived the stop", daemon)
			}
			if es := svc.GetExitStatus(); !es.WaitStatus.Signaled() || es.WaitStatus.Signal() != syscall.SIGTERM {
				t.Errorf("exit status %+v, want the daemon killed by SIGTERM", es)
			}
		})
	}
}

// MAINPID= naming a process that is not the service's, PID 1, or no
// process at all is refused: the main process stays, and it is logged.
func TestMainPIDRefusesStrangers(t *testing.T) {
	stranger := exec.Command("sleep", "30")
	if err := stranger.Start(); err != nil {
		t.Skip(err)
	}
	defer func() { _ = stranger.Process.Kill(); _ = stranger.Wait() }()
	for _, tc := range []struct{ name, target string }{
		{"unrelated", strconv.Itoa(stranger.Process.Pid)},
		{"pid1", "1"},
		{"manager", strconv.Itoa(os.Getpid())},
		{"absent", "1073741808"},
		{"garbage", "12x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			set, logger := newTestSet()
			svc, _ := mainPIDService(t, set, "mpstranger", "name", "SLINIT_MAINPID_TARGET="+tc.target)
			set.StartService(svc)
			if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
				t.Fatalf("state %v, want STARTED (READY=1 in the same message)", st)
			}
			launcher := launchPIDOf(svc)
			if !waitMP(t, 2*time.Second, func() bool { return logger.hasError("MAINPID=") }) {
				t.Errorf("the refusal was not logged")
			}
			if pid := svc.PID(); pid != launcher {
				t.Fatalf("main pid %d, want the launcher %d kept", pid, launcher)
			}
		})
	}
	if !procAlive(stranger.Process.Pid) {
		t.Error("the stranger was signalled")
	}
}

// Stopping after a refused MAINPID= signals the real main process, and
// not the process the message named.
func TestMainPIDRefusedStrangerNotSignalled(t *testing.T) {
	stranger := exec.Command("sleep", "30")
	if err := stranger.Start(); err != nil {
		t.Skip(err)
	}
	defer func() { _ = stranger.Process.Kill(); _ = stranger.Wait() }()
	set, _ := newTestSet()
	svc, _ := mainPIDService(t, set, "mpstranger2", "name", "SLINIT_MAINPID_TARGET="+strconv.Itoa(stranger.Process.Pid))
	set.StartService(svc)
	mustState(t, svc, StateStarted, 5*time.Second)
	time.Sleep(200 * time.Millisecond)
	set.StopService(svc)
	mustState(t, svc, StateStopped, 5*time.Second)
	if !procAlive(stranger.Process.Pid) {
		t.Fatal("the process named by a refused MAINPID= was killed by the stop")
	}
}

// With notify-access = main, a MAINPID= from another process of the
// service is not taken, nor its READY=1.
func TestMainPIDNotifyAccessMain(t *testing.T) {
	set, _ := newTestSet()
	svc, _ := mainPIDService(t, set, "mpaccess", "selfname")
	svc.SetNotifyAccess(NotifyAccessMain, true)
	set.StartService(svc)
	time.Sleep(800 * time.Millisecond)
	launcher := launchPIDOf(svc)
	if st, pid := svc.State(), svc.PID(); st != StateStarting || pid != launcher {
		t.Fatalf("state %v pid %d, want STARTING with the launcher %d as main", st, pid, launcher)
	}
}

// Without notify-access = main, the same message from the main
// process's child is taken: the child is the main process now.
func TestMainPIDFromChild(t *testing.T) {
	set, _ := newTestSet()
	svc, _ := mainPIDService(t, set, "mpchild", "selfname")
	set.StartService(svc)
	if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	launcher := launchPIDOf(svc)
	if !waitMP(t, 2*time.Second, func() bool { return svc.PID() != launcher && svc.PID() > 0 }) {
		t.Fatalf("main pid still the launcher's")
	}
	if parentPID(svc.PID()) != launcher {
		t.Errorf("main pid %d is not the launcher's child", svc.PID())
	}
}

// The main process can be handed back to the process slinit launched,
// which slinit then follows as before: its exit is the service's.
func TestMainPIDBackToLauncher(t *testing.T) {
	set, _ := newTestSet()
	svc, _ := mainPIDService(t, set, "mpback", "selfname", "SLINIT_MAINPID_BACK=1")
	set.StartService(svc)
	if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	launcher := launchPIDOf(svc)
	if !waitMP(t, 2*time.Second, func() bool { return svc.PID() != launcher }) {
		t.Fatal("never adopted the daemon")
	}
	if !waitMP(t, 3*time.Second, func() bool { return svc.PID() == launcher }) {
		t.Fatalf("main pid %d, want the launcher %d back", svc.PID(), launcher)
	}
	_ = syscall.Kill(launcher, syscall.SIGKILL)
	if st := waitForState(t, svc, StateStopped, 5*time.Second); st != StateStopped {
		t.Fatalf("state %v after the launcher was killed, want STOPPED", st)
	}
	if es := svc.GetExitStatus(); !es.WaitStatus.Signaled() || es.WaitStatus.Signal() != syscall.SIGKILL {
		t.Errorf("exit status %+v, want the launcher's SIGKILL", es)
	}
}

// The launched process, still running, can take the main process back
// itself: it is the service's own, though no longer its main process.
func TestMainPIDLauncherTakesItBack(t *testing.T) {
	set, _ := newTestSet()
	cue := t.TempDir() + "/cue"
	svc, _ := mainPIDService(t, set, "mptake", "selfname", "SLINIT_MAINPID_WAIT="+cue)
	set.StartService(svc)
	if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	launcher := launchPIDOf(svc)
	if !waitMP(t, 2*time.Second, func() bool { return svc.PID() != launcher }) {
		t.Fatal("never adopted the daemon")
	}
	if err := os.WriteFile(cue, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if !waitMP(t, 5*time.Second, func() bool { return svc.PID() == launcher }) {
		t.Fatalf("main pid %d, want the launcher %d, which named itself", svc.PID(), launcher)
	}
}

// NOTIFYACCESS=none: the service's later messages are dropped, until it
// is started again.
func TestNotifyAccessOverride(t *testing.T) {
	set, _ := newTestSet()
	svc, _ := mainPIDService(t, set, "mpnone", "access")
	set.StartService(svc)
	time.Sleep(800 * time.Millisecond)
	if st := svc.State(); st != StateStarting {
		t.Fatalf("state %v, want STARTING: READY=1 came after NOTIFYACCESS=none", st)
	}
	if a, set := svc.Record().effectiveNotifyAccess(); !set || a != NotifyAccessNone {
		t.Errorf("notify-access %v (set %v), want none", a, set)
	}
	set.StopService(svc)
	mustState(t, svc, StateStopped, 5*time.Second)
	// The second run sends no NOTIFYACCESS=, and its READY=1 counts.
	set.StartService(svc)
	if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
		t.Fatalf("state %v on the next start, want STARTED: NOTIFYACCESS= outlived its run", st)
	}
}

func launchPIDOf(svc *ProcessService) int {
	svc.services.queueMu.RLock()
	defer svc.services.queueMu.RUnlock()
	return svc.launchPID
}

// A process that joins the service's process group from outside (any
// process in the same session can) does not become a process the
// service's notifications may come from: not READY=1, not MAINPID=.
func TestNotifyGroupJoinerIsNoSender(t *testing.T) {
	set, _ := newTestSet()
	process.SetNotifySocketRoot(t.TempDir())
	svc := NewProcessService(set, "mpjoined")
	svc.SetCommand([]string{"/bin/sleep", "60"})
	svc.SetReadyNotificationSD(true)
	set.AddService(svc)
	set.StartService(svc)
	defer func() {
		set.StopService(svc)
		mustState(t, svc, StateStopped, 5*time.Second)
	}()
	var sock string
	mustMP(t, 2*time.Second, "a notify socket", func() bool { sock = svc.notifySocketPath(); return sock != "" })
	main := svc.PID()
	j := exec.Command(os.Args[0])
	j.Env = append(os.Environ(), "SLINIT_MAINPID_HELPER=joiner", "NOTIFY_SOCKET="+sock,
		"SLINIT_MAINPID_PGID="+strconv.Itoa(main))
	err := j.Run()
	if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 4 {
		t.Skip("cannot join the service's process group here")
	}
	if err != nil {
		t.Fatalf("joiner: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if st, pid := svc.State(), svc.PID(); st != StateStarting || pid != main {
		t.Fatalf("state %v pid %d after a group joiner's READY=1 and MAINPID=, want STARTING with %d", st, pid, main)
	}
}

// The daemon's worker, in the process group (or session) slinit created
// for the launcher, goes when the daemon does, as a launched main
// process's group always went with it: after the launcher has exited
// too, nothing else would have ended it.
func TestMainPIDDaemonExitSweepsWorker(t *testing.T) {
	for _, setsid := range []bool{false, true} {
		t.Run("setsid="+strconv.FormatBool(setsid), func(t *testing.T) {
			asSubreaper(t)
			set, _ := newTestSet()
			env := []string{"SLINIT_MAINPID_WORKER=1"}
			if setsid {
				env = append(env, "SLINIT_MAINPID_SETSID=1")
			}
			svc, goFile := mainPIDService(t, set, "mpworker", "launcher", env...)
			set.StartService(svc)
			if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
				t.Fatalf("state %v, want STARTED", st)
			}
			launcher := launchPIDOf(svc)
			if !waitMP(t, 3*time.Second, func() bool { return svc.PID() != launcher && svc.PID() > 0 }) {
				t.Fatal("not adopted")
			}
			var worker int
			waitMP(t, 3*time.Second, func() bool {
				b, _ := os.ReadFile(goFile + ".worker")
				worker, _ = strconv.Atoi(string(b))
				return worker > 0
			})
			if worker <= 0 {
				t.Fatal("no worker")
			}
			defer syscall.Kill(worker, syscall.SIGKILL)
			mustMP(t, 2*time.Second, "the launcher gone", func() bool { return !procAlive(launcher) })
			_ = os.WriteFile(goFile, nil, 0o644)
			if st := waitForState(t, svc, StateStopped, 5*time.Second); st != StateStopped {
				t.Fatalf("state %v after the daemon exited, want STOPPED", st)
			}
			if !waitMP(t, 2*time.Second, func() bool { return !procAlive(worker) }) {
				t.Fatalf("worker %d outlived its service", worker)
			}
		})
	}
}

// Stopped, a daemon that exits on SIGTERM takes a worker that ignores it
// along: the worker is swept with the daemon's group.
func TestMainPIDStopSweepsStubbornWorker(t *testing.T) {
	asSubreaper(t)
	set, _ := newTestSet()
	svc, goFile := mainPIDService(t, set, "mpstubborn", "launcher", "SLINIT_MAINPID_WORKER=1")
	set.StartService(svc)
	if st := waitForState(t, svc, StateStarted, 5*time.Second); st != StateStarted {
		t.Fatalf("state %v, want STARTED", st)
	}
	launcher := launchPIDOf(svc)
	mustMP(t, 3*time.Second, "the daemon adopted", func() bool { return svc.PID() != launcher && svc.PID() > 0 })
	var worker int
	waitMP(t, 3*time.Second, func() bool {
		b, _ := os.ReadFile(goFile + ".worker")
		worker, _ = strconv.Atoi(string(b))
		return worker > 0
	})
	if worker <= 0 {
		t.Fatal("no worker")
	}
	defer syscall.Kill(worker, syscall.SIGKILL)
	mustMP(t, 2*time.Second, "the launcher gone", func() bool { return !procAlive(launcher) })
	// The worker ignores the stop signal: SIGSTOP holds SIGTERM pending.
	_ = syscall.Kill(worker, syscall.SIGSTOP)
	set.StopService(svc)
	if st := waitForState(t, svc, StateStopped, 5*time.Second); st != StateStopped {
		t.Fatalf("state %v after stop, want STOPPED", st)
	}
	if !waitMP(t, 2*time.Second, func() bool { return !procAlive(worker) }) {
		t.Fatalf("worker %d outlived the stop", worker)
	}
}
