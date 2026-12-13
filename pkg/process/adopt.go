package process

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sunlightlinux/slinit/internal/crashguard"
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

	// lastPgrp and lastSid are the group and session the process was
	// last seen in while alive (noteIDs): what its exit reports when
	// the zombie was reaped before it could be read.
	lastPgrp, lastSid atomic.Int64
}

// routedWait bounds how long a process found exited, but not collectable
// by waitid, is waited for on the exit router: PID 1's reaper may have
// taken it, and routes the status right after. A process another parent
// reaped is never routed, and costs this much delay before it is
// reported as vanished.
var routedWait = 250 * time.Millisecond

// adoptedBeforeStat runs just before the exited process's /proc entry
// is read: a test reaps it there, as PID 1's reaper can.
var adoptedBeforeStat = func(int) {}

// adoptedWaitid is waitidPidfd; a test stands in for PID 1's reaper
// winning the race to the zombie.
var adoptedWaitid = waitidPidfd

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
	a.noteIDs()
	crashguard.Go("process.adoptProcess/watch", a.watch)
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

// Alive reports whether the process is still running, and notes its
// group and session while it is.
func (a *AdoptedProcess) Alive() bool {
	return a.noteIDs()
}

// noteIDs reads the process's group and session and keeps them if the
// pidfd confirms afterwards that it is still running, so the read was
// its own. Reports whether it is running.
func (a *AdoptedProcess) noteIDs() bool {
	_, pg, sid, ok := procStatIDs(a.pid)
	alive, _ := pidfdAlive(a.f)
	if ok && alive {
		a.lastPgrp.Store(int64(pg))
		a.lastSid.Store(int64(sid))
	}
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
	// While the process is an unreaped zombie its /proc entry is still
	// its own: who its parent is (and so whether a status can come
	// here), and the group and session it leaves. The pidfd signal
	// after the read confirms it was not reaped before it.
	adoptedBeforeStat(a.pid)
	ppid, pg, sid, statOK := procStatIDs(a.pid)
	if statOK && !pidfdUnreaped(a.f) {
		statOK = false
	}
	if statOK {
		exit.Pgrp, exit.Sid = pg, sid
	} else {
		// Reaped already (PID 1's reaper is quick): the ids it was
		// last seen with while alive.
		exit.Pgrp, exit.Sid = int(a.lastPgrp.Load()), int(a.lastSid.Load())
	}
	var si siginfoChild
	var werr error
	_ = rc.Control(func(fd uintptr) {
		// WNOHANG: the process has exited, so if it is ours to collect
		// this returns at once; if it is not ours, ECHILD.
		werr = adoptedWaitid(int(fd), &si, unix.WEXITED|unix.WNOHANG)
	})
	switch {
	case werr == nil && si.Pid != 0:
		exit.Status = si.waitStatus()
	case !statOK || ppid == os.Getpid():
		// Ours, so PID 1's reaper took it, and routes the status right
		// after; or reaped before its /proc entry could be read, most
		// likely by that same reaper, whose route may not have run yet.
		// Either way the registration stays until routedWait: the
		// route follows the reap, and a child started meanwhile with
		// the same number registers over this one, not under it. Only
		// a process known not to be slinit's lets go at once (below).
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
	default:
		// Not ours: no status will be routed here. Let the pid number
		// go at once, so a child slinit starts next with the same
		// number is not taken for this one; a status routed before
		// that is still in the channel.
		a.router.unregisterIf(a.pid, a.routed)
		select {
		case st := <-a.routed:
			exit.Status = st
		default:
			exit.Vanished = true
		}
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

// pidfdUnreaped reports whether the pidfd's process has not been reaped:
// it is running or a zombie, so its pid number, and /proc entry, are
// still its own.
func pidfdUnreaped(f *os.File) bool {
	rc, err := f.SyscallConn()
	if err != nil {
		return false
	}
	var serr error
	if rc.Control(func(fd uintptr) { serr = unix.PidfdSendSignal(int(fd), 0, nil, 0) }) != nil {
		return false
	}
	return serr == nil
}

// procStatIDs is pid's parent, process group and session from
// /proc/PID/stat; ok false when it cannot be read.
func procStatIDs(pid int) (ppid, pgrp, sid int, ok bool) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, 0, false
	}
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, 0, false
	}
	f := bytes.Fields(b[i+1:]) // state ppid pgrp session ...
	if len(f) < 4 {
		return 0, 0, 0, false
	}
	pp, e1 := strconv.Atoi(string(f[1]))
	pg, e2 := strconv.Atoi(string(f[2]))
	sd, e3 := strconv.Atoi(string(f[3]))
	return pp, pg, sd, e1 == nil && e2 == nil && e3 == nil
}
