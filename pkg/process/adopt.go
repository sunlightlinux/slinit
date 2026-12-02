package process

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Adopting a main process slinit did not fork.
//
// A service may name another of its processes as its main process with
// sd_notify's MAINPID= — the daemon a launcher forked, say, before the
// launcher exits. slinit then supervises that process instead: its exit
// is the service's exit, and stop and reload signals go to it.
//
// It is not slinit's child, so cmd.Wait() is not available. It is held
// by a pidfd instead, opened before the process is judged, so the judging
// and everything after it are about one process and never about another
// that inherited its pid number. The pidfd is waited on in the netpoller,
// as a launched child's is (pidfdwait.go), and signals go through it.
//
// Its wait status is had where the kernel allows: when its launcher
// exits it is re-parented to the nearest subreaper, which for slinit as
// PID 1 (or a container's subreaper) is slinit, and then it is collected
// here with waitid(P_PIDFD), or by PID 1's orphan reaper and routed here
// through the exit router. A process whose parent is someone else is
// reaped by them, and its exit is reported as ChildExit.Vanished.

// ErrNotAlive is returned by AdoptProcess for a process that has exited
// (a zombie included) or does not exist.
var ErrNotAlive = errors.New("process does not exist or has exited")

// ErrManagedChild is returned by AdoptProcess for a process slinit
// started itself and is already waiting for.
var ErrManagedChild = errors.New("process is one slinit started and waits for itself")

// AdoptedProcess is a process supervised by its pidfd. Exit delivers its
// termination once; Release stops the watch.
type AdoptedProcess struct {
	pid    int
	f      *os.File // the pidfd, in the netpoller
	exitCh chan ChildExit

	router *ExitRouter
	routed <-chan syscall.WaitStatus

	releaseOnce sync.Once
	released    chan struct{}
}

// routedWait bounds how long a process found exited, but not collectable
// by waitid, is waited for on the exit router: PID 1's reaper may have
// taken it, and routes the status right after. A process another parent
// reaped is never routed, and costs this much delay before it is
// reported as vanished.
var routedWait = 250 * time.Millisecond

// AdoptProcess opens a pidfd for pid, calls check(pid) — which judges
// the process from /proc and returns an error to refuse it — and then
// confirms through the pidfd that the process is still running, so that
// what check read was about this process. On success the process is
// watched: Exit delivers its termination.
func AdoptProcess(pid int, check func(pid int) error) (*AdoptedProcess, error) {
	return adoptProcess(DefaultExitRouter, pid, check)
}

func adoptProcess(router *ExitRouter, pid int, check func(pid int) error) (*AdoptedProcess, error) {
	if pid <= 0 {
		return nil, fmt.Errorf("invalid pid %d", pid)
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		if err == unix.ESRCH {
			return nil, ErrNotAlive
		}
		return nil, fmt.Errorf("pidfd_open: %w", err)
	}
	f, err := pidfdFile(fd)
	if err != nil {
		return nil, err
	}
	if check != nil {
		if err := check(pid); err != nil {
			f.Close()
			return nil, err
		}
	}
	// Registered before the liveness check below: an exit after the
	// check is then routed here, and anything the router held for this
	// pid number before it belonged to an earlier process.
	routed, ok := router.RegisterLive(pid)
	if !ok {
		f.Close()
		return nil, ErrManagedChild
	}
	if alive, err := pidfdAlive(f); err != nil || !alive {
		router.unregisterIf(pid, routed)
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, ErrNotAlive
	}
	a := &AdoptedProcess{
		pid:      pid,
		f:        f,
		exitCh:   make(chan ChildExit, 1),
		router:   router,
		routed:   routed,
		released: make(chan struct{}),
	}
	go a.watch()
	return a, nil
}

// pidfdFile puts a pidfd into the netpoller.
func pidfdFile(fd int) (*os.File, error) {
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("pidfd: %w", err)
	}
	f := os.NewFile(uintptr(fd), "pidfd")
	if f == nil {
		unix.Close(fd)
		return nil, errors.New("pidfd: invalid descriptor")
	}
	// ErrNoDeadline: not pollable (a kernel before 5.3), and a wait on it
	// would hold a thread for the process's whole life.
	if err := f.SetReadDeadline(time.Time{}); err != nil {
		f.Close()
		return nil, fmt.Errorf("pidfd not pollable: %w", err)
	}
	return f, nil
}

// pidfdAlive reports whether the pidfd's process is still running: not
// exited, so not a zombie, and therefore not reaped either, and its pid
// number still its own.
func pidfdAlive(f *os.File) (bool, error) {
	rc, err := f.SyscallConn()
	if err != nil {
		return false, err
	}
	var alive bool
	var serr error
	if err := rc.Control(func(fd uintptr) {
		if serr = unix.PidfdSendSignal(int(fd), 0, nil, 0); serr != nil {
			return
		}
		alive = !pidfdReadable(int(fd))
	}); err != nil {
		return false, err
	}
	if serr == unix.ESRCH {
		return false, nil
	}
	return alive, serr
}

// PID is the adopted process's pid.
func (a *AdoptedProcess) PID() int { return a.pid }

// Exit delivers the process's termination, once, and is then closed. It
// is closed without a value when the watch is released first.
func (a *AdoptedProcess) Exit() <-chan ChildExit { return a.exitCh }

// Signal sends sig to the process through its pidfd: never to another
// process that has since taken its pid number. ESRCH once it has exited
// or the watch is released.
func (a *AdoptedProcess) Signal(sig syscall.Signal) error {
	rc, err := a.f.SyscallConn()
	if err != nil {
		return syscall.ESRCH
	}
	var serr error
	if err := rc.Control(func(fd uintptr) {
		serr = unix.PidfdSendSignal(int(fd), sig, nil, 0)
	}); err != nil {
		return syscall.ESRCH // closed: released, or exited and done
	}
	return serr
}

// Alive reports whether the process is still running.
func (a *AdoptedProcess) Alive() bool {
	alive, _ := pidfdAlive(a.f)
	return alive
}

// Release stops watching: Exit is closed without a value unless the exit
// was already delivered. The process itself is left alone. Idempotent.
func (a *AdoptedProcess) Release() {
	a.releaseOnce.Do(func() {
		close(a.released)
		// Wake the watch from its wait in the netpoller.
		_ = a.f.SetReadDeadline(time.Unix(1, 0))
	})
}

// watch waits for the process to exit and delivers how it went.
func (a *AdoptedProcess) watch() {
	defer close(a.exitCh)
	defer a.f.Close()
	defer a.router.unregisterIf(a.pid, a.routed)

	rc, err := a.f.SyscallConn()
	if err != nil {
		return
	}
	for {
		rerr := rc.Read(func(fd uintptr) bool { return pidfdReadable(int(fd)) })
		select {
		case <-a.released:
			return
		default:
		}
		if alive, _ := pidfdAlive(a.f); !alive {
			break
		}
		if rerr != nil {
			// Not expected: only Release sets a deadline. Do not spin.
			time.Sleep(50 * time.Millisecond)
		}
	}

	exit := ChildExit{PID: a.pid}
	var si siginfoChild
	var werr error
	_ = rc.Control(func(fd uintptr) {
		// WNOHANG: the process has exited, so if it is ours to collect
		// this returns at once; if it is not ours, ECHILD.
		werr = waitidPidfd(int(fd), &si, unix.WEXITED|unix.WNOHANG)
	})
	switch {
	case werr == nil && si.Pid != 0:
		exit.Status = si.waitStatus()
	default:
		t := time.NewTimer(routedWait)
		select {
		case st := <-a.routed:
			exit.Status = st
		case <-t.C:
			exit.Vanished = true
		case <-a.released:
			t.Stop()
			return
		}
		t.Stop()
	}
	select {
	case <-a.released:
		return
	default:
	}
	a.exitCh <- exit
}

// unregisterIf removes pid's registration if it is still ch: a later
// registration of the same pid number, after this one was routed and the
// number reused, is not this caller's to remove.
func (r *ExitRouter) unregisterIf(pid int, ch <-chan syscall.WaitStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.m[pid]; ok && (<-chan syscall.WaitStatus)(cur) == ch {
		delete(r.m, pid)
	}
}
