package main

import (
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// target is a process to stop, held by a pidfd: a stop schedule waits
// between its signals, and a pid freed meanwhile can be another process
// by the time the next one is sent.
type target struct {
	pid int
	fd  int // -1 where the kernel has no pidfds: then the pid is used
}

// openTarget opens pid. ok is false if there is no such process.
func openTarget(pid int) (t target, ok bool) {
	fd, err := unix.PidfdOpen(pid, 0)
	if err == syscall.ESRCH {
		return target{pid: pid, fd: -1}, false
	}
	if err != nil {
		// No pidfds (before Linux 5.3, or filtered), or a thread's id.
		return target{pid: pid, fd: -1}, processAlive(pid)
	}
	return target{pid: pid, fd: fd}, true
}

func (t target) close() {
	if t.fd >= 0 {
		unix.Close(t.fd)
	}
}

func (t target) signal(sig syscall.Signal) error {
	if t.fd < 0 {
		return syscall.Kill(t.pid, sig)
	}
	return unix.PidfdSendSignal(t.fd, sig, nil, 0)
}

// alive reports whether the process still runs. One that has exited and
// waits for its parent to reap it (a zombie) does not.
func (t target) alive() bool {
	if t.fd < 0 {
		return processAlive(t.pid)
	}
	return !t.waitGone(0)
}

// waitGone waits up to d for the process to exit.
func (t target) waitGone(d time.Duration) bool {
	if t.fd < 0 {
		if d > 0 && processAlive(t.pid) {
			time.Sleep(d)
		}
		return !processAlive(t.pid)
	}
	// A pidfd is readable once its process has exited.
	fds := []unix.PollFd{{Fd: int32(t.fd), Events: unix.POLLIN}}
	n, err := unix.Poll(fds, int(d/time.Millisecond))
	return err == nil && n > 0
}
