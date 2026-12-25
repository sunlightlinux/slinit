// Package lateexec replaces the process by a program under resource limits
// the Go runtime cannot live under. slinit-runner starts a service with it,
// slinit-inetd an instance.
package lateexec

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Exec is a process's last act: enter its cgroup, set the limits, install
// the seccomp filters, execve. Under RLIMIT_AS or RLIMIT_DATA any heap growth, and
// under RLIMIT_NPROC any new thread, is a fatal runtime error, and
// syscall.Exec allocates (it copies argv and the environment), so a
// service with such a limit failed to start now and then, and one with a
// large environment always. Everything is therefore built beforehand, and
// from the first limit to the execve only run and the raw system calls it
// makes execute.
type Exec struct {
	Prog    string // the caller's name, for its error line
	Limits  []Limit
	Filters [][]unix.SockFilter // in install order; they need no-new-privs
	Path    string
	Argv    []string
	Env     []string

	// StdoutAsStderr gives the program its standard output as its
	// standard error too. Until then, and for an execve that fails, what
	// this process has to say goes to the standard error it was given.
	StdoutAsStderr bool

	// CgroupProcs, when not 0, is a descriptor of the cgroup.procs of the
	// cgroup to enter, whose limits may leave no room for a Go program
	// either. It is to be close-on-exec.
	CgroupProcs int
}

// Limit is one resource limit to set.
type Limit struct {
	Resource int
	Rlim     unix.Rlimit
	what     string
}

// Spec is l as ParseLimits reads it.
func (l Limit) Spec() string {
	return fmt.Sprintf("%d:%d:%d", l.Resource, l.Rlim.Cur, l.Rlim.Max)
}

// prepared is an Exec in the form run needs.
type prepared struct {
	limits []Limit
	filter []*unix.SockFprog
	path   *byte
	argv   []*byte
	envv   []*byte
	dupErr bool
	errFd  uintptr
	cgroup uintptr

	prog     string
	execWhat string
	errText  [256]string
	msg      [1024]byte
	self     [1]byte // what makes cgroup.procs take the writer
}

// ParseLimits reads RESOURCE:SOFT:HARD, in numbers.
func ParseLimits(specs []string) ([]Limit, error) {
	var out []Limit
	for _, spec := range specs {
		var l Limit
		if _, err := fmt.Sscanf(spec, "%d:%d:%d", &l.Resource, &l.Rlim.Cur, &l.Rlim.Max); err != nil {
			return nil, fmt.Errorf("%q: %w", spec, err)
		}
		name := fmt.Sprintf("rlimit %d", l.Resource)
		switch l.Resource {
		case unix.RLIMIT_AS:
			name = "rlimit-as"
		case unix.RLIMIT_DATA:
			name = "rlimit-data"
		case unix.RLIMIT_NPROC:
			name = "rlimit-nproc"
		case unix.RLIMIT_STACK:
			name = "rlimit-stack"
		}
		l.what = name + " = " + limitText(l.Rlim.Cur) + ":" + limitText(l.Rlim.Max)
		out = append(out, l)
	}
	return out, nil
}

func limitText(v uint64) string {
	if v == unix.RLIM_INFINITY {
		return "unlimited"
	}
	return strconv.FormatUint(v, 10)
}

// RaiseHardLimits makes the limits ones that Exec can set once the process
// is the service's user, who may not raise a hard limit: it raises the
// hard limits that have to be raised now, and where that is refused lowers
// the request to what the kernel allows, as systemd does
// (setrlimit_closest). The soft limits, which are the ones that bind the
// Go runtime, stay.
func RaiseHardLimits(prog string, limits []Limit) {
	for i := range limits {
		l := &limits[i]
		var cur unix.Rlimit
		// Not getrlimit(2): the service's system call filter is in place,
		// and it lets prlimit64 through (filterDenies in pkg/process).
		if err := unix.Prlimit(0, l.Resource, nil, &cur); err != nil || l.Rlim.Max <= cur.Max {
			continue
		}
		err := unix.Prlimit(0, l.Resource, &unix.Rlimit{Cur: cur.Cur, Max: l.Rlim.Max}, nil)
		if err == nil {
			continue
		}
		fmt.Fprintf(os.Stderr, "%s: warn: %s: the hard limit stays %d: %v\n", prog, l.what, cur.Max, err)
		l.Rlim.Max = cur.Max
		l.Rlim.Cur = min(l.Rlim.Cur, cur.Max)
	}
}

func (x Exec) prepare() (*prepared, error) {
	e := &prepared{limits: x.Limits, prog: x.Prog + ": ", execWhat: "exec " + x.Path, errFd: 2,
		cgroup: uintptr(x.CgroupProcs), self: [1]byte{'0'}}
	for _, p := range x.Filters {
		e.filter = append(e.filter, &unix.SockFprog{Len: uint16(len(p)), Filter: &p[0]})
	}
	if x.StdoutAsStderr {
		fd, err := unix.FcntlInt(2, unix.F_DUPFD_CLOEXEC, 3)
		if err != nil {
			return nil, fmt.Errorf("standard error: %w", err)
		}
		e.dupErr, e.errFd = true, uintptr(fd)
	}
	var err error
	if e.path, err = syscall.BytePtrFromString(x.Path); err != nil {
		return nil, fmt.Errorf("exec %s: %w", x.Path, err)
	}
	if e.argv, err = syscall.SlicePtrFromStrings(x.Argv); err != nil {
		return nil, fmt.Errorf("exec %s: %w", x.Path, err)
	}
	if e.envv, err = syscall.SlicePtrFromStrings(x.Env); err != nil {
		return nil, fmt.Errorf("exec %s: %w", x.Path, err)
	}
	for i := range e.errText {
		e.errText[i] = syscall.Errno(i).Error()
	}
	return e, nil
}

// Do returns only when it cannot even try, with the reason. A limit, a
// filter or an execve that is refused ends the process: a line on standard
// error and exit status 2.
func (x Exec) Do() error {
	e, err := x.prepare()
	if err != nil {
		return err
	}
	// Nothing else may run Go code from here on. With the garbage
	// collector off (a GOMEMLIMIT meant for the service included) and
	// its last cycle over, and one P, which this goroutine keeps as it
	// is never preempted in nosplit code and raw system calls do not
	// give the P up, no other thread can allocate or start a thread.
	debug.SetGCPercent(-1)
	debug.SetMemoryLimit(math.MaxInt64)
	runtime.GC()
	runtime.GOMAXPROCS(1)

	// syscall.Exec gives RLIMIT_NOFILE back the soft limit the runtime
	// raised at startup; the raw execve does not. Only package syscall
	// knows the value, so have it do that now: no file is named "". Last,
	// since it also waits for a thread being created to exist: the thread
	// that creates them for this locked one has no P, and is not stopped
	// with the others.
	_ = syscall.Exec("", []string{""}, nil)
	e.run()
	runtime.KeepAlive(e)
	return fmt.Errorf("%s failed", e.execWhat) // even exit_group was refused
}

// run must not allocate, grow the stack or be preempted: nosplit, here and
// in all it calls.
//
//go:nosplit
//go:norace
func (e *prepared) run() {
	if e.cgroup != 0 {
		// Not without it: the service would run past its limits.
		if _, _, errno := syscall.RawSyscall(unix.SYS_WRITE, e.cgroup, uintptr(unsafe.Pointer(&e.self[0])), 1); errno != 0 {
			e.fail("cannot enter the service's cgroup", errno)
			return
		}
	}
	for i := range e.limits {
		l := &e.limits[i]
		if _, _, errno := syscall.RawSyscall6(unix.SYS_PRLIMIT64, 0, uintptr(l.Resource),
			uintptr(unsafe.Pointer(&l.Rlim)), 0, 0, 0); errno != 0 {
			e.fail(l.what, errno)
			return
		}
	}
	if e.dupErr {
		// Before the filters, which may refuse it.
		if _, _, errno := syscall.RawSyscall(unix.SYS_DUP3, 1, 2, 0); errno != 0 {
			e.fail("standard error", errno)
			return
		}
	}
	if len(e.filter) > 0 {
		if _, _, errno := syscall.RawSyscall6(unix.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0, 0); errno != 0 {
			e.fail("seccomp prerequisite: prctl(PR_SET_NO_NEW_PRIVS)", errno)
			return
		}
	}
	for _, f := range e.filter {
		if _, _, errno := syscall.RawSyscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, 0,
			uintptr(unsafe.Pointer(f))); errno != 0 {
			e.fail("seccomp install: seccomp(SET_MODE_FILTER)", errno)
			return
		}
	}
	_, _, errno := syscall.RawSyscall(unix.SYS_EXECVE, uintptr(unsafe.Pointer(e.path)),
		uintptr(unsafe.Pointer(&e.argv[0])), uintptr(unsafe.Pointer(&e.envv[0])))
	e.fail(e.execWhat, errno)
}

// fail is slinit-runner's error exit without the runtime: the same line on
// stderr, the same exit code.
//
//go:nosplit
//go:norace
func (e *prepared) fail(what string, errno syscall.Errno) {
	n := copy(e.msg[:], e.prog)
	n += copy(e.msg[n:len(e.msg)-128], what) // a long path may be cut, the reason not
	n += copy(e.msg[n:], ": ")
	n += copy(e.msg[n:], e.errText[errno&255])
	n += copy(e.msg[n:], "\n")
	syscall.RawSyscall(unix.SYS_WRITE, e.errFd, uintptr(unsafe.Pointer(&e.msg[0])), uintptr(n))
	syscall.RawSyscall(unix.SYS_EXIT_GROUP, 2, 0, 0)
}
