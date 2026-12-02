package process

import (
	"errors"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestParseNotifyMessageMainPID(t *testing.T) {
	for _, tc := range []struct {
		body string
		pid  int
		has  bool
	}{
		{"MAINPID=4242", 4242, true},
		{"READY=1\nMAINPID=17\nSTATUS=x", 17, true},
		{"MAINPID=0", -1, true},
		{"MAINPID=-5", -1, true},
		{"MAINPID=+5", -1, true},
		{"MAINPID=007", -1, true},
		{"MAINPID=12a", -1, true},
		{"MAINPID=", -1, true},
		{"MAINPID=99999999999", -1, true},
		{"MAINPID=2147483647", 2147483647, true},
		{"MAINPID=2147483648", -1, true},
		{"READY=1", 0, false},
	} {
		m := ParseNotifyMessage([]byte(tc.body))
		if m.MainPID != tc.pid || m.HasMainPID != tc.has {
			t.Errorf("%q: MainPID %d has %v, want %d %v", tc.body, m.MainPID, m.HasMainPID, tc.pid, tc.has)
		}
	}
}

func TestParseNotifyMessageNotifyAccess(t *testing.T) {
	if m := ParseNotifyMessage([]byte("NOTIFYACCESS=all")); m.NotifyAccess != "all" {
		t.Errorf("NotifyAccess %q, want all", m.NotifyAccess)
	}
	if m := ParseNotifyMessage([]byte("READY=1")); m.NotifyAccess != "" {
		t.Errorf("NotifyAccess %q without the key", m.NotifyAccess)
	}
	// EXIT_STATUS= is informational in systemd too: nothing to carry.
	if m := ParseNotifyMessage([]byte("EXIT_STATUS=3")); m != (NotifyMessage{}) {
		t.Errorf("EXIT_STATUS=3 parsed into %+v", m)
	}
}

// startSleep starts a sleep slinit-style is not waiting for: the test
// process is its parent, and nothing else will reap it.
func startSleep(t *testing.T, secs string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", secs)
	if err := cmd.Start(); err != nil {
		t.Skipf("sleep: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd
}

func adoptForTest(t *testing.T, r *ExitRouter, pid int, check func(int) error) *AdoptedProcess {
	t.Helper()
	a, err := adoptProcess(r, pid, check)
	if errors.Is(err, syscall.ENOSYS) {
		t.Skip("no pidfd_open")
	}
	if err != nil {
		t.Fatalf("adopt %d: %v", pid, err)
	}
	return a
}

func waitAdoptedExit(t *testing.T, a *AdoptedProcess, within time.Duration) ChildExit {
	t.Helper()
	select {
	case e, ok := <-a.Exit():
		if !ok {
			t.Fatal("Exit closed without a value")
		}
		return e
	case <-time.After(within):
		t.Fatalf("no exit for %d within %v", a.PID(), within)
	}
	return ChildExit{}
}

// A process that is the adopter's child is collected with its real
// status, through the pidfd.
func TestAdoptProcessOwnChildStatus(t *testing.T) {
	cmd := startSleep(t, "30")
	r := NewExitRouter()
	a := adoptForTest(t, r, cmd.Process.Pid, nil)
	if err := a.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	e := waitAdoptedExit(t, a, 5*time.Second)
	if e.PID != cmd.Process.Pid || !e.Signaled() || e.Status.Signal() != syscall.SIGTERM || e.Vanished {
		t.Errorf("exit %+v, want pid %d killed by SIGTERM", e, cmd.Process.Pid)
	}
	if err := a.Signal(syscall.SIGTERM); err == nil {
		t.Error("Signal after the exit succeeded")
	}
	if _, ok := <-a.Exit(); ok {
		t.Error("Exit delivered twice")
	}
	r.mu.Lock()
	n := len(r.m)
	r.mu.Unlock()
	if n != 0 {
		t.Errorf("%d registrations left in the router", n)
	}
}

// A process reaped by somebody else is reported as vanished, not as a
// clean exit.
func TestAdoptProcessNotOursVanishes(t *testing.T) {
	// sh reaps its own sleep; the test only adopts the sleep.
	cmd := exec.Command("sh", "-c", "sleep 0.4 & echo $!; wait")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	defer cmd.Wait()
	buf := make([]byte, 32)
	n, _ := out.Read(buf)
	pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil {
		t.Fatalf("pid %q: %v", buf[:n], err)
	}
	a := adoptForTest(t, NewExitRouter(), pid, nil)
	e := waitAdoptedExit(t, a, 5*time.Second)
	if !e.Vanished || e.Exited() || e.Signaled() {
		t.Errorf("exit %+v, want vanished", e)
	}
}

// A status the exit router delivers is the adopted process's status:
// the process is slinit's child, and PID 1's reaper (played here by the
// test) collects it before the watch's own waitid can.
func TestAdoptProcessRoutedStatus(t *testing.T) {
	cmd := exec.Command("sh", "-c", "kill -STOP $$; exit 3")
	r := NewExitRouter()
	reaped := make(chan struct{})
	adoptedWaitid = func(fd int, si *siginfoChild, opts int) error {
		pid := cmd.Process.Pid
		var ws syscall.WaitStatus
		if _, err := syscall.Wait4(pid, &ws, 0, nil); err == nil {
			r.Route(pid, ws)
		}
		close(reaped)
		return syscall.ECHILD
	}
	defer func() { adoptedWaitid = waitidPidfd }()
	// It stops itself until adopted, so it cannot exit first.
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	for !procStopped(cmd.Process.Pid) {
		time.Sleep(5 * time.Millisecond)
	}
	a := adoptForTest(t, r, cmd.Process.Pid, nil)
	_ = syscall.Kill(cmd.Process.Pid, syscall.SIGCONT)
	e := waitAdoptedExit(t, a, 5*time.Second)
	<-reaped
	if e.Vanished || !e.Exited() || e.Status.ExitStatus() != 3 {
		t.Errorf("exit %+v, want the routed exit code 3", e)
	}
}

func TestAdoptProcessRefusals(t *testing.T) {
	r := NewExitRouter()
	// No such process.
	if _, err := adoptProcess(r, 0x3ffffff0, nil); !errors.Is(err, ErrNotAlive) {
		t.Errorf("absent pid: %v, want ErrNotAlive", err)
	}
	// A zombie.
	z := exec.Command("true")
	if err := z.Start(); err != nil {
		t.Skip(err)
	}
	for !procZombie(z.Process.Pid) {
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := adoptProcess(r, z.Process.Pid, nil); !errors.Is(err, ErrNotAlive) {
		t.Errorf("zombie: %v, want ErrNotAlive", err)
	}
	_ = z.Wait()
	// The check refuses.
	cmd := startSleep(t, "30")
	refuse := errors.New("not the service's")
	if _, err := adoptProcess(r, cmd.Process.Pid, func(int) error { return refuse }); !errors.Is(err, refuse) {
		t.Errorf("refused by the check: %v", err)
	}
	// A process somebody already waits for through the router.
	r.Register(cmd.Process.Pid)
	if _, err := adoptProcess(r, cmd.Process.Pid, nil); !errors.Is(err, ErrManagedChild) {
		t.Errorf("registered pid: %v, want ErrManagedChild", err)
	}
	// A thread id is not a process.
	if tid := otherThreadID(); tid > 0 {
		if _, err := adoptProcess(r, tid, nil); err == nil {
			t.Errorf("thread %d adopted", tid)
		}
	}
}

// Release ends the watch without a value, and leaves the process alone.
func TestAdoptProcessRelease(t *testing.T) {
	cmd := startSleep(t, "30")
	r := NewExitRouter()
	a := adoptForTest(t, r, cmd.Process.Pid, nil)
	a.Release()
	a.Release()
	select {
	case _, ok := <-a.Exit():
		if ok {
			t.Fatal("a value after Release")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Exit not closed by Release")
	}
	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Errorf("the process went with the watch: %v", err)
	}
	r.mu.Lock()
	n := len(r.m)
	r.mu.Unlock()
	if n != 0 {
		t.Errorf("%d registrations left in the router", n)
	}
}

// RegisterLive drops a status held for an earlier process with the same
// pid number, where Register hands it over.
func TestRegisterLiveDropsStalePending(t *testing.T) {
	r := NewExitRouter()
	r.Route(4242, syscall.WaitStatus(1<<8))
	ch, ok := r.RegisterLive(4242)
	if !ok {
		t.Fatal("RegisterLive refused a free pid")
	}
	select {
	case st := <-ch:
		t.Fatalf("stale status %v handed to a live process", st)
	default:
	}
	if _, ok := r.RegisterLive(4242); ok {
		t.Error("a second registration of the same pid accepted")
	}
	r.unregisterIf(4242, make(chan syscall.WaitStatus))
	if _, ok := r.RegisterLive(4242); ok {
		t.Error("unregisterIf removed a registration that was not its own")
	}
	r.unregisterIf(4242, ch)
	if _, ok := r.RegisterLive(4242); !ok {
		t.Error("unregisterIf did not free the slot")
	}
}

// Sync returns only after the handler has been given every message sent
// before it, and its own barrier never reaches the handler.
func TestNotifySocketSync(t *testing.T) {
	old := notifySocketRoot
	SetNotifySocketRoot(t.TempDir())
	defer SetNotifySocketRoot(old)
	l, err := NewNotifySocketListener("sync", uint32(os.Getuid()), uint32(os.Getgid()))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Stop()
	h := &slowHandler{}
	l.Start(h)
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: l.Path(), Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := 0; i < 3; i++ {
		if _, err := c.Write([]byte("STATUS=" + strconv.Itoa(i))); err != nil {
			t.Fatal(err)
		}
	}
	if !l.Sync(5 * time.Second) {
		t.Fatal("Sync did not complete")
	}
	if got := h.count(); got != 3 {
		t.Fatalf("Sync returned with %d of 3 messages handled", got)
	}
	l.Stop()
	if l.Sync(time.Second) {
		t.Error("Sync on a stopped listener reported success")
	}
}

type slowHandler struct {
	mu sync.Mutex
	n  int
}

func (h *slowHandler) OnNotify(m NotifyMessage, fds []*os.File) {
	time.Sleep(50 * time.Millisecond)
	h.mu.Lock()
	h.n++
	h.mu.Unlock()
}

func (h *slowHandler) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

func procZombie(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	i := strings.LastIndexByte(string(b), ')')
	return i >= 0 && i+2 < len(b) && b[i+2] == 'Z'
}

// otherThreadID returns the id of a thread of this process other than
// its main one, 0 if there is none to be found.
func otherThreadID() int {
	ents, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return 0
	}
	for _, e := range ents {
		if tid, err := strconv.Atoi(e.Name()); err == nil && tid != os.Getpid() {
			return tid
		}
	}
	return 0
}

// A process known not to be slinit's child (its zombie's parent is
// another process) gets no routed status, so its registration is let go
// as soon as its exit is seen: a child slinit starts next with the same
// pid number cannot have its status routed to the old adoption. Not
// after routedWait. Its parent is stopped, so the zombie stays readable.
func TestAdoptProcessNotOursUnregistersAtOnce(t *testing.T) {
	old := routedWait
	routedWait = 10 * time.Second
	cmd := exec.Command("sh", "-c", "sleep 0.3 & echo $!; kill -STOP $$; wait")
	out, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		routedWait = old
		t.Skip(err)
	}
	defer cmd.Wait()
	defer cmd.Process.Signal(syscall.SIGCONT)
	buf := make([]byte, 32)
	n, _ := out.Read(buf)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	r := NewExitRouter()
	a := adoptForTest(t, r, pid, nil)
	defer func() {
		// The watch reads routedWait: restore it once the watch is done.
		a.Release()
		for range a.Exit() {
		}
		routedWait = old
	}()
	e := waitAdoptedExit(t, a, 3*time.Second)
	if !e.Vanished {
		t.Errorf("exit %+v, want vanished", e)
	}
	if r.registered(pid) {
		t.Error("still registered after the exit was delivered")
	}
}

// The exit of a zombie slinit's own child carries the group and session
// it left, read before it was reaped.
func TestAdoptProcessExitCarriesGroup(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	defer cmd.Process.Release()
	a := adoptForTest(t, NewExitRouter(), cmd.Process.Pid, nil)
	_ = a.Signal(syscall.SIGKILL)
	e := waitAdoptedExit(t, a, 5*time.Second)
	if e.Pgrp != cmd.Process.Pid || e.Sid != mySid() {
		t.Errorf("exit pgrp %d sid %d, want %d and ours", e.Pgrp, e.Sid, cmd.Process.Pid)
	}
}

// KillGroupMembers kills every member of the group, reaps the killed
// children nobody waits for, and leaves one the exit router has a
// waiter for to that waiter, which KillProcessGroup's wait4(-pgid)
// would have taken.
func TestKillGroupMembers(t *testing.T) {
	leader := exec.Command("sleep", "30")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leader.Start(); err != nil {
		t.Skip(err)
	}
	pg := leader.Process.Pid
	member := exec.Command("sleep", "30")
	member.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pg}
	if err := member.Start(); err != nil {
		t.Fatal(err)
	}
	mpid := member.Process.Pid
	member.Process.Release()
	DefaultExitRouter.Register(pg)
	defer DefaultExitRouter.Unregister(pg)
	if n := KillGroupMembers(pg, false); n != 2 {
		t.Errorf("killed %d, want 2", n)
	}
	err := leader.Wait()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Errorf("the registered leader's own wait got %v, want its SIGKILL", err)
	}
	if _, err := os.Stat("/proc/" + strconv.Itoa(mpid)); err == nil {
		t.Errorf("member %d left behind (a zombie: not reaped)", mpid)
	}
	if n := KillGroupMembers(pg, false); n != 0 {
		t.Errorf("a second sweep killed %d", n)
	}
}

func mySid() int {
	sid, _ := unix.Getsid(0)
	return sid
}

func procStopped(pid int) bool {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	i := strings.LastIndexByte(string(b), ')')
	return i >= 0 && i+2 < len(b) && b[i+2] == 'T'
}

// PID 1's reaper reaps the exited process before the watch reads its
// /proc entry, and routes its status a moment later. The exit is still
// the routed status, not vanished, and still carries the group and
// session the process was seen in alive, which the service sweeps.
func TestAdoptProcessReapedBeforeStatRead(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	pid := cmd.Process.Pid
	cmd.Process.Release()
	r := NewExitRouter()
	routed := make(chan struct{})
	adoptedBeforeStat = func(p int) {
		var ws syscall.WaitStatus
		if _, err := syscall.Wait4(p, &ws, 0, nil); err != nil {
			close(routed)
			return
		}
		go func() {
			time.Sleep(30 * time.Millisecond)
			r.Route(p, ws)
			close(routed)
		}()
	}
	defer func() { adoptedBeforeStat = func(int) {} }()
	a := adoptForTest(t, r, pid, nil)
	_ = a.Signal(syscall.SIGTERM)
	e := waitAdoptedExit(t, a, 5*time.Second)
	<-routed
	if e.Vanished || !e.Signaled() || e.Status.Signal() != syscall.SIGTERM {
		t.Errorf("exit %+v, want the routed SIGTERM", e)
	}
	if e.Pgrp != pid || e.Sid != pid {
		t.Errorf("exit pgrp %d sid %d, want %d for both (its own session)", e.Pgrp, e.Sid, pid)
	}
}
